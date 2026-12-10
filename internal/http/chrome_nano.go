package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/chromenano"
	"github.com/A2gent/brute/internal/session"
)

const (
	chromeNanoPageKind      = "nano"
	chromeNanoActionPrefix  = "nano_"
	chromeNanoPromptTimeout = 120 * time.Second
	chromeNanoControlWait   = 30 * time.Second
	chromeNanoAbortTTL      = 5 * time.Second
)

var errChromeNanoNotConnected = errors.New("the A2gent Chrome extension is not connected; open Chrome with the extension loaded and at least one regular tab")

var detectChromeNanoModelFile = func() chromenano.ModelFile {
	return chromenano.DetectModelFile(chromenano.DefaultDetectEnv())
}

type chromeNanoState struct {
	Availability     string   `json:"availability"`
	DownloadProgress *float64 `json:"download_progress,omitempty"`
	Error            string   `json:"error,omitempty"`
}

func (s *chromeNanoState) normalized() *chromeNanoState {
	out := chromeNanoState{Availability: chromenano.AvailabilityUnsupported}
	if s == nil {
		return &out
	}
	out = *s
	out.Availability = strings.ToLower(strings.TrimSpace(out.Availability))
	switch out.Availability {
	case chromenano.AvailabilityAvailable, chromenano.AvailabilityDownloadable, chromenano.AvailabilityDownloading, chromenano.AvailabilityUnavailable:
	default:
		out.Availability = chromenano.AvailabilityUnsupported
	}
	out.Error = strings.TrimSpace(out.Error)
	return &out
}

type ChromeNanoStatusResponse struct {
	ExtensionConnected bool                 `json:"extension_connected"`
	Availability       string               `json:"availability"`
	DownloadProgress   *float64             `json:"download_progress,omitempty"`
	Error              string               `json:"error,omitempty"`
	ModelFile          chromenano.ModelFile `json:"model_file"`
	Ready              bool                 `json:"ready"`
	CanDownload        bool                 `json:"can_download"`
	ShowHint           bool                 `json:"show_hint"`
	Hint               string               `json:"hint"`
}

func (b *chromeExtensionBridge) nanoPage() (string, chromeNanoState, bool) {
	if b == nil {
		return "", chromeNanoState{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *chromeExtensionPageState
	for _, page := range b.pages {
		if page.Kind != chromeNanoPageKind || !page.activeAt() {
			continue
		}
		if best == nil || page.LastSeenAt.After(best.LastSeenAt) {
			best = page
		}
	}
	if best == nil {
		return "", chromeNanoState{}, false
	}
	return best.PageID, *best.Nano.normalized(), true
}

type chromeNanoTransport struct {
	bridge *chromeExtensionBridge
}

func (t chromeNanoTransport) Call(ctx context.Context, action string, params map[string]any, onEvent func(json.RawMessage)) (json.RawMessage, error) {
	pageID, _, ok := t.bridge.nanoPage()
	if !ok {
		return nil, errChromeNanoNotConnected
	}
	timeout := chromeNanoPromptTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < timeout {
			timeout = remaining
		}
	}
	command, err := t.bridge.enqueueWithEvents(pageID, action, params, timeout, onEvent != nil)
	if err != nil {
		return nil, err
	}
	defer t.bridge.cancel(command.ID)

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case event := <-command.Events:
			onEvent(event)
		case result := <-command.ResultCh:
			for drained := false; !drained && command.Events != nil; {
				select {
				case event := <-command.Events:
					onEvent(event)
				default:
					drained = true
				}
			}
			if !result.OK {
				if result.Error == "" {
					return nil, fmt.Errorf("Gemini Nano request failed")
				}
				return nil, errors.New(result.Error)
			}
			return result.Result, nil
		case <-ctx.Done():
			t.abort(pageID, command.ID)
			return nil, ctx.Err()
		case <-timer.C:
			t.abort(pageID, command.ID)
			return nil, fmt.Errorf("timed out waiting for Gemini Nano after %s", timeout)
		}
	}
}

func (t chromeNanoTransport) abort(pageID, commandID string) {
	_, _ = t.bridge.enqueue(pageID, chromenano.ActionAbort, map[string]interface{}{"command_id": commandID}, chromeNanoAbortTTL)
}

func (s *Server) chromeNanoReady() bool {
	_, state, ok := s.chromeExtensionBridge.nanoPage()
	return ok && state.Availability == chromenano.AvailabilityAvailable
}

func (s *Server) chromeNanoStatus() ChromeNanoStatusResponse {
	status := ChromeNanoStatusResponse{Availability: "unknown", ModelFile: detectChromeNanoModelFile()}
	if _, state, ok := s.chromeExtensionBridge.nanoPage(); ok {
		status.ExtensionConnected = true
		status.Availability = state.Availability
		status.DownloadProgress = state.DownloadProgress
		status.Error = state.Error
	}
	status.Ready = status.ExtensionConnected && status.Availability == chromenano.AvailabilityAvailable
	status.CanDownload = status.ExtensionConnected && status.Availability == chromenano.AvailabilityDownloadable
	status.ShowHint = status.ModelFile.Found || status.CanDownload || status.Availability == chromenano.AvailabilityDownloading
	status.Hint = chromeNanoHint(status)
	return status
}

func chromeNanoHint(status ChromeNanoStatusResponse) string {
	const usage = " Use it only for helper prompts: router classification, session titles and summaries."
	if !status.ExtensionConnected {
		if status.ModelFile.Found {
			return fmt.Sprintf("Gemini Nano %s is already downloaded by Chrome (%s). Open Chrome with the A2gent extension to use it.", status.ModelFile.Version, status.ModelFile.Channel) + usage
		}
		return "Load the A2gent Chrome extension in Chrome 138+ to use Chrome built-in AI."
	}
	switch status.Availability {
	case chromenano.AvailabilityAvailable:
		return "Gemini Nano is ready in Chrome." + usage
	case chromenano.AvailabilityDownloadable:
		return "Chrome can download Gemini Nano (several GB, needs about 22 GB free disk). Click Download to start." + usage
	case chromenano.AvailabilityDownloading:
		return "Chrome is downloading Gemini Nano."
	case chromenano.AvailabilityUnavailable:
		return "This device or Chrome build cannot run Gemini Nano (it needs a supported GPU with more than 4 GB VRAM or 16 GB RAM, and about 22 GB free disk)."
	default:
		return "This Chrome has no Prompt API (LanguageModel). Update to Chrome 138+ on desktop."
	}
}

func (s *Server) decorateChromeNanoProviderResponse(resp *ProviderConfigResponse) {
	status := s.chromeNanoStatus()
	resp.HelperOnly = true
	resp.ChromeNano = &status
}

func (s *Server) handleChromeNanoStatus(w http.ResponseWriter, r *http.Request) {
	s.refreshChromeNanoDownloading(r.Context())
	s.jsonResponse(w, http.StatusOK, s.chromeNanoStatus())
}

func (s *Server) refreshChromeNanoDownloading(ctx context.Context) {
	if _, state, ok := s.chromeExtensionBridge.nanoPage(); !ok || state.Availability != chromenano.AvailabilityDownloading {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, chromeNanoControlWait)
	defer cancel()
	_, _ = chromeNanoTransport{bridge: s.chromeExtensionBridge}.Call(ctx, chromenano.ActionAvailability, map[string]any{}, nil)
}

func (s *Server) handleChromeNanoDownload(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.chromeExtensionBridge.nanoPage(); !ok {
		s.errorResponse(w, http.StatusConflict, errChromeNanoNotConnected.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), chromeNanoControlWait)
	defer cancel()
	result, err := chromeNanoTransport{bridge: s.chromeExtensionBridge}.Call(ctx, chromenano.ActionDownload, map[string]any{}, nil)
	if err != nil {
		s.errorResponse(w, http.StatusBadGateway, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusAccepted, map[string]interface{}{
		"result": result,
		"status": s.chromeNanoStatus(),
	})
}

func helperOnlyProviderError(ref string) error {
	return fmt.Errorf("%s is a helper-only model (about 6k tokens of context, no tool calling) and cannot run agents. Select it for router classification, session titles or summaries instead", providerDisplayName(ref))
}

func providerDisplayName(ref string) string {
	if def := config.GetProviderDefinitionForRef(ref); def != nil {
		return def.DisplayName
	}
	return ref
}

func (s *Server) resolveAgentExecutionTarget(ctx context.Context, providerType config.ProviderType, model string, userPrompt string, sess *session.Session) (*executionTarget, error) {
	if config.IsHelperOnlyProvider(string(providerType)) {
		return nil, helperOnlyProviderError(string(providerType))
	}
	target, err := s.resolveExecutionTarget(ctx, providerType, model, userPrompt, sess)
	if err == nil && config.IsHelperOnlyProvider(string(target.ProviderType)) {
		return nil, helperOnlyProviderError(string(target.ProviderType))
	}
	return target, err
}
