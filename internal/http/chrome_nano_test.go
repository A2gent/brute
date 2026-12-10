package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/chromenano"
	"nhooyr.io/websocket"
	"nhooyr.io/websocket/wsjson"
)

func newChromeNanoTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	t.Setenv("A2GENT_PARENT_PROXY_URL", "")
	return newChromeExtensionWSTestServer(t)
}

func stubChromeNanoModelFile(t *testing.T, file chromenano.ModelFile) {
	t.Helper()
	previous := detectChromeNanoModelFile
	detectChromeNanoModelFile = func() chromenano.ModelFile { return file }
	t.Cleanup(func() { detectChromeNanoModelFile = previous })
}

func registerChromeNanoWSTestPage(t *testing.T, ctx context.Context, server *Server, httpServer *httptest.Server, availability string) *websocket.Conn {
	t.Helper()
	conn, _, err := dialChromeExtensionWS(t, ctx, httpServer, "chrome-extension://abcdef")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	sendChromeNanoRegistration(t, ctx, conn, availability)
	waitForChromeNanoAvailability(t, ctx, server, availability)
	return conn
}

func sendChromeNanoRegistration(t *testing.T, ctx context.Context, conn *websocket.Conn, availability string) {
	t.Helper()
	msg := chromeExtensionWSMessage{Type: "register", chromeExtensionRegisterRequest: chromeExtensionRegisterRequest{
		PageID: "nano-client-1", ClientID: "client-1", Kind: chromeNanoPageKind,
		Nano: &chromeNanoState{Availability: availability},
	}}
	if err := wsjson.Write(ctx, conn, msg); err != nil {
		t.Fatalf("register: %v", err)
	}
}

func waitForChromeNanoAvailability(t *testing.T, ctx context.Context, server *Server, availability string) {
	t.Helper()
	for {
		if _, state, ok := server.chromeExtensionBridge.nanoPage(); ok && state.Availability == availability {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("nano page did not reach availability %q: %v", availability, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func chromeNanoProviderFromList(t *testing.T, server *Server) ProviderConfigResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/providers/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /providers returned %d: %s", rec.Code, rec.Body.String())
	}
	var providers []ProviderConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &providers); err != nil {
		t.Fatalf("decode providers: %v", err)
	}
	for _, provider := range providers {
		if provider.Type == string(config.ProviderChromeNano) {
			return provider
		}
	}
	t.Fatalf("chrome_nano provider missing from list")
	return ProviderConfigResponse{}
}

func TestChromeNanoProviderAvailability(t *testing.T) {
	t.Run("not connected without model file", func(t *testing.T) {
		stubChromeNanoModelFile(t, chromenano.ModelFile{})
		server, _ := newChromeNanoTestServer(t)
		provider := chromeNanoProviderFromList(t, server)
		if provider.Configured || !provider.HelperOnly || provider.ChromeNano == nil {
			t.Fatalf("unexpected provider: %+v", provider)
		}
		if provider.ChromeNano.ExtensionConnected || provider.ChromeNano.ShowHint || provider.ChromeNano.CanDownload {
			t.Fatalf("unexpected status: %+v", provider.ChromeNano)
		}
		if server.providerConfiguredForUse(config.ProviderChromeNano) {
			t.Fatal("chrome_nano must not be usable without the extension")
		}
	})

	t.Run("model file on disk shows a hint but is not usable", func(t *testing.T) {
		stubChromeNanoModelFile(t, chromenano.ModelFile{Found: true, Path: "/x/weights.bin", Version: "2025.8.8.1141", Channel: "stable"})
		server, _ := newChromeNanoTestServer(t)
		provider := chromeNanoProviderFromList(t, server)
		if provider.Configured || !provider.ChromeNano.ShowHint || !strings.Contains(provider.ChromeNano.Hint, "2025.8.8.1141") {
			t.Fatalf("unexpected provider: %+v status %+v", provider, provider.ChromeNano)
		}
	})

	t.Run("downloadable offers download", func(t *testing.T) {
		stubChromeNanoModelFile(t, chromenano.ModelFile{})
		server, httpServer := newChromeNanoTestServer(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		registerChromeNanoWSTestPage(t, ctx, server, httpServer, chromenano.AvailabilityDownloadable)
		provider := chromeNanoProviderFromList(t, server)
		if provider.Configured || !provider.ChromeNano.CanDownload || !provider.ChromeNano.ShowHint || !provider.ChromeNano.ExtensionConnected {
			t.Fatalf("unexpected status: %+v", provider.ChromeNano)
		}
	})

	t.Run("available is configured and re-registration updates state", func(t *testing.T) {
		stubChromeNanoModelFile(t, chromenano.ModelFile{})
		server, httpServer := newChromeNanoTestServer(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn := registerChromeNanoWSTestPage(t, ctx, server, httpServer, chromenano.AvailabilityDownloading)
		if server.chromeNanoReady() {
			t.Fatal("downloading model must not be ready")
		}
		sendChromeNanoRegistration(t, ctx, conn, chromenano.AvailabilityAvailable)
		waitForChromeNanoAvailability(t, ctx, server, chromenano.AvailabilityAvailable)
		provider := chromeNanoProviderFromList(t, server)
		if !provider.Configured || !provider.ChromeNano.Ready || !server.providerConfiguredForUse(config.ProviderChromeNano) {
			t.Fatalf("expected ready provider, got %+v status %+v", provider, provider.ChromeNano)
		}
		conn.Close(websocket.StatusNormalClosure, "")
		deadline := time.Now().Add(2 * time.Second)
		for server.chromeNanoReady() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if server.chromeNanoReady() {
			t.Fatal("disconnect must make chrome_nano unavailable")
		}
	})
}

func TestChromeNanoStateNormalization(t *testing.T) {
	if got := (*chromeNanoState)(nil).normalized().Availability; got != chromenano.AvailabilityUnsupported {
		t.Fatalf("nil state = %q", got)
	}
	if got := (&chromeNanoState{Availability: " Available "}).normalized().Availability; got != chromenano.AvailabilityAvailable {
		t.Fatalf("got %q", got)
	}
	if got := (&chromeNanoState{Availability: "weird"}).normalized().Availability; got != chromenano.AvailabilityUnsupported {
		t.Fatalf("got %q", got)
	}
}

func TestChromeNanoPageIsHiddenFromBrowserControl(t *testing.T) {
	stubChromeNanoModelFile(t, chromenano.ModelFile{})
	server, httpServer := newChromeNanoTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	registerChromeNanoWSTestPage(t, ctx, server, httpServer, chromenano.AvailabilityAvailable)

	if pages := server.chromeExtensionBridge.listPages(); len(pages) != 0 {
		t.Fatalf("nano page must not be listed: %+v", pages)
	}
	if _, err := server.chromeExtensionBridge.enqueue("", "eval", nil, time.Second); err == nil {
		t.Fatal("nano page must not be the default browser page")
	}
	if _, err := server.chromeExtensionBridge.enqueue("nano-client-1", "eval", nil, time.Second); err == nil {
		t.Fatal("browser actions must be rejected for the nano page")
	}
}

func TestChromeNanoPromptStreamsOverWebSocket(t *testing.T) {
	stubChromeNanoModelFile(t, chromenano.ModelFile{})
	server, httpServer := newChromeNanoTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := registerChromeNanoWSTestPage(t, ctx, server, httpServer, chromenano.AvailabilityAvailable)

	client, err := server.createBaseLLMClient(config.ProviderChromeNano, "")
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	streaming, ok := client.(llm.StreamingClient)
	if !ok {
		t.Fatalf("chrome_nano client must support streaming")
	}

	type outcome struct {
		resp     *llm.ChatResponse
		streamed string
		err      error
	}
	done := make(chan outcome, 1)
	go func() {
		var streamed strings.Builder
		resp, err := streaming.ChatStream(ctx, &llm.ChatRequest{
			SystemPrompt: "Title the session.",
			Messages:     []llm.Message{{Role: "user", Content: "Fix login"}},
		}, func(event llm.StreamEvent) error {
			streamed.WriteString(event.ContentDelta)
			return nil
		})
		done <- outcome{resp, streamed.String(), err}
	}()

	var frame chromeExtensionWSCommand
	if err := wsjson.Read(ctx, conn, &frame); err != nil {
		t.Fatalf("read command: %v", err)
	}
	if frame.PageID != "nano-client-1" || frame.Command.Action != chromenano.ActionPrompt || frame.Command.Params["stream"] != true {
		t.Fatalf("unexpected frame: %+v", frame.Command)
	}
	for _, text := range []string{"Login ", "fix"} {
		event, _ := json.Marshal(map[string]string{"type": "delta", "text": text})
		if err := wsjson.Write(ctx, conn, chromeExtensionWSMessage{Type: "event", CommandID: frame.Command.ID, Event: event}); err != nil {
			t.Fatalf("send event: %v", err)
		}
	}
	if err := wsjson.Write(ctx, conn, chromeExtensionWSMessage{
		Type: "result", CommandID: frame.Command.ID, OK: true,
		chromeExtensionRegisterRequest: chromeExtensionRegisterRequest{PageID: "nano-client-1"},
		Result:                         json.RawMessage(`{"text":"Login fix","input_usage":12}`),
	}); err != nil {
		t.Fatalf("send result: %v", err)
	}

	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("chat failed: %v", got.err)
		}
		if got.resp.Content != "Login fix" || got.streamed != "Login fix" || got.resp.Usage.InputTokens != 12 {
			t.Fatalf("unexpected outcome: %+v streamed=%q", got.resp, got.streamed)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for chat")
	}
}

func TestChromeNanoPromptFailsWithoutExtension(t *testing.T) {
	server, _ := newChromeNanoTestServer(t)
	client, err := server.createBaseLLMClient(config.ProviderChromeNano, "")
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	_, err = client.Chat(context.Background(), &llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("expected not connected error, got %v", err)
	}
}

func TestChromeNanoDownloadRequiresExtension(t *testing.T) {
	server, _ := newChromeNanoTestServer(t)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/providers/chrome_nano/download", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestChromeNanoDownloadForwardsCommand(t *testing.T) {
	stubChromeNanoModelFile(t, chromenano.ModelFile{})
	server, httpServer := newChromeNanoTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := registerChromeNanoWSTestPage(t, ctx, server, httpServer, chromenano.AvailabilityDownloadable)

	recCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/providers/chrome_nano/download", nil))
		recCh <- rec
	}()
	var frame chromeExtensionWSCommand
	if err := wsjson.Read(ctx, conn, &frame); err != nil {
		t.Fatalf("read command: %v", err)
	}
	if frame.Command.Action != chromenano.ActionDownload {
		t.Fatalf("unexpected action %q", frame.Command.Action)
	}
	if err := wsjson.Write(ctx, conn, chromeExtensionWSMessage{Type: "result", CommandID: frame.Command.ID, OK: true, Result: json.RawMessage(`{"started":true,"via":"offscreen"}`)}); err != nil {
		t.Fatalf("send result: %v", err)
	}
	rec := <-recCh
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"via":"offscreen"`) {
		t.Fatalf("unexpected response %d: %s", rec.Code, rec.Body.String())
	}
}

func TestChromeNanoIsRejectedForAgentUse(t *testing.T) {
	server, _ := newChromeNanoTestServer(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/providers/active", strings.NewReader(`{"provider":"chrome_nano"}`))
	server.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "helper-only") {
		t.Fatalf("expected helper-only rejection, got %d: %s", rec.Code, rec.Body.String())
	}

	target, err := server.resolveExecutionTarget(context.Background(), config.ProviderChromeNano, "", "hi", nil)
	if err != nil || target.ProviderType != config.ProviderChromeNano {
		t.Fatalf("expected chrome_nano agent target, got %v, %v", target, err)
	}

	if _, err := server.normalizeAndValidateRouterRules([]config.RouterRule{{Match: "titles", Provider: "chrome_nano", Model: "gemini-nano"}}); err == nil || !strings.Contains(err.Error(), "helper-only") {
		t.Fatalf("expected routing rule rejection, got %v", err)
	}

	if _, err := server.normalizeAndValidateFallbackChain([]config.FallbackChainNode{{Provider: "chrome_nano", Model: "gemini-nano"}, {Provider: "lmstudio", Model: "x"}}); err == nil || !strings.Contains(err.Error(), "helper-only") {
		t.Fatalf("expected fallback rejection, got %v", err)
	}
}

func TestChromeNanoHint(t *testing.T) {
	cases := []struct {
		name   string
		status ChromeNanoStatusResponse
		want   string
	}{
		{"no extension", ChromeNanoStatusResponse{}, "Load the A2gent Chrome extension"},
		{"file only", ChromeNanoStatusResponse{ModelFile: chromenano.ModelFile{Found: true, Version: "1", Channel: "beta"}}, "already downloaded"},
		{"available", ChromeNanoStatusResponse{ExtensionConnected: true, Availability: chromenano.AvailabilityAvailable}, "ready"},
		{"downloadable", ChromeNanoStatusResponse{ExtensionConnected: true, Availability: chromenano.AvailabilityDownloadable}, "Click Download"},
		{"downloading", ChromeNanoStatusResponse{ExtensionConnected: true, Availability: chromenano.AvailabilityDownloading}, "downloading"},
		{"unavailable", ChromeNanoStatusResponse{ExtensionConnected: true, Availability: chromenano.AvailabilityUnavailable}, "cannot run"},
		{"unsupported", ChromeNanoStatusResponse{ExtensionConnected: true, Availability: chromenano.AvailabilityUnsupported}, "Chrome 138+"},
	}
	for _, tc := range cases {
		if got := chromeNanoHint(tc.status); !strings.Contains(got, tc.want) {
			t.Errorf("%s: hint %q does not contain %q", tc.name, got, tc.want)
		}
	}
}

func TestChromeNanoStatusRefreshesStaleDownloading(t *testing.T) {
	stubChromeNanoModelFile(t, chromenano.ModelFile{})
	server, httpServer := newChromeNanoTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := registerChromeNanoWSTestPage(t, ctx, server, httpServer, chromenano.AvailabilityDownloading)

	go func() {
		var frame chromeExtensionWSCommand
		if err := wsjson.Read(ctx, conn, &frame); err != nil || frame.Command.Action != chromenano.ActionAvailability {
			return
		}
		_ = wsjson.Write(ctx, conn, chromeExtensionWSMessage{Type: "register", chromeExtensionRegisterRequest: chromeExtensionRegisterRequest{
			PageID: "nano-client-1", ClientID: "client-1", Kind: chromeNanoPageKind,
			Nano: &chromeNanoState{Availability: chromenano.AvailabilityAvailable},
		}})
		_ = wsjson.Write(ctx, conn, chromeExtensionWSMessage{Type: "result", CommandID: frame.Command.ID, OK: true, Result: json.RawMessage(`{"availability":"available"}`)})
	}()

	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/providers/chrome_nano/status", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ready":true`) {
		t.Fatalf("expected refreshed ready status, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestChromeNanoWithoutBridgeIsUnavailable(t *testing.T) {
	t.Setenv("A2GENT_PARENT_PROXY_URL", "")
	server := &Server{config: config.DefaultConfig()}
	if server.chromeNanoReady() || server.providerConfiguredForUse(config.ProviderChromeNano) {
		t.Fatal("chrome_nano must be unavailable without an extension bridge")
	}
}
