package integrationtools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/A2gent/brute/internal/logging"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

const (
	browserChromeSetupAttempts       = 2
	browserChromeSetupAttemptTimeout = 10 * time.Second
	browserChromeSetupRetryDelay     = 250 * time.Millisecond
	browserChromeLaunchWait          = 3 * time.Second
)

// isChromeRunning reports whether any Google Chrome process is currently running.
// Integration tests use this to decide whether they can safely launch a throwaway instance.
func isChromeRunning() bool {
	cmd := exec.Command("pgrep", "-x", "Google Chrome")
	err := cmd.Run()
	return err == nil
}

func (t *BrowserChromeTool) ensureBrowser(probeCtx, connectionCtx context.Context) error {
	// Check if existing browser connection is still valid
	if t.browser != nil {
		// Try to verify the connection is still alive
		_, err := t.browser.Context(probeCtx).Version()
		if err == nil {
			return nil
		}
		// Connection is dead, reset it
		logging.Info("Browser connection is stale, reconnecting...")
		t.dropBrowserConnection()
	}

	logging.Info("Connecting to Chrome on port %s...", t.debugPort)

	headless := t.headlessEnabled()
	binary := resolveBrowserChromeBinary(headless, t.binaryLookup)

	resolvedURL, resolveErr := resolveChromeWebSocketURL(probeCtx, t.debugPort)
	if resolveErr == nil {
		browser := rod.New().Context(connectionCtx).ControlURL(resolvedURL)
		if err := browser.Connect(); err == nil {
			if !t.retireLaunchServicesHeadless(probeCtx, browser, binary) {
				logging.Info("Connected to Chrome via resolved URL: %s", resolvedURL)
				t.attachBrowser(probeCtx, browser, headless)
				return nil
			}
		}
	}
	if err := probeCtx.Err(); err != nil {
		return err
	}

	logging.Info("No debuggable Chrome instance found on port %s, launching agent Chrome...", t.debugPort)

	userDataDir := t.userDataDir
	if binary.isolated {
		userDataDir = t.headlessUserDataDir
		if err := os.MkdirAll(userDataDir, 0o755); err != nil {
			return fmt.Errorf("failed to create headless user data directory: %w", err)
		}
	} else if err := PrepareAgentChromeLaunchLayout(t.userDataDir, t.profileDir, t.profileDirectory); err != nil {
		return err
	}
	if headless && !binary.isolated {
		logging.Warn("No chrome-headless-shell, Chrome for Testing or Chromium found; headless agent runs on Google Chrome and holds com.google.Chrome in LaunchServices until idle shutdown. Install one with `npx @puppeteer/browsers install chrome-headless-shell@stable` or set CHROME_HEADLESS_PATH")
	}

	logging.Info("Launching %s with user-data-dir: %s (headless: %v)", binary.path, userDataDir, headless)

	cmd := exec.Command(binary.path, t.launchArgs(binary, headless)...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to launch Chrome: %w", err)
	}
	go func() { _ = cmd.Wait() }()

	logging.Info("Chrome launched, PID: %d", cmd.Process.Pid)

	if err := waitForBrowserChromeRetry(probeCtx, browserChromeLaunchWait); err != nil {
		_ = cmd.Process.Kill()
		return err
	}

	resolvedURL, resolveErr = resolveChromeWebSocketURL(probeCtx, t.debugPort)
	if resolveErr != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("failed to resolve Chrome URL: %w", resolveErr)
	}
	logging.Info("Resolved WebSocket URL: %s", resolvedURL)

	browser := rod.New().Context(connectionCtx).ControlURL(resolvedURL)
	if err := browser.Connect(); err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("failed to connect to Chrome: %w", err)
	}

	logging.Info("Connected to Chrome successfully")
	if headless {
		t.launchedProcess = cmd.Process
	}
	t.attachBrowser(probeCtx, browser, headless)
	return nil
}

func (t *BrowserChromeTool) attachBrowser(ctx context.Context, browser *rod.Browser, headless bool) {
	t.browser = browser
	t.headlessConnected = headless && isHeadlessBrowser(ctx, browser)
}

func isHeadlessBrowser(ctx context.Context, browser *rod.Browser) bool {
	version, err := browser.Context(ctx).Version()
	return err == nil && strings.Contains(version.UserAgent, "HeadlessChrome")
}

// retireLaunchServicesHeadless closes a headless agent instance running from the Google Chrome
// bundle when an isolated binary is available, so it stops holding com.google.Chrome.
func (t *BrowserChromeTool) retireLaunchServicesHeadless(ctx context.Context, browser *rod.Browser, binary browserChromeBinary) bool {
	if !binary.isolated || !isHeadlessBrowser(ctx, browser) {
		return false
	}
	if debugPortOwnerExecutable(ctx, t.debugPort) != googleChromeExecutable {
		return false
	}
	logging.Info("Closing headless Google Chrome on port %s; relaunching with %s", t.debugPort, binary.path)
	_ = proto.BrowserClose{}.Call(browser.Context(ctx))
	deadline := time.Now().Add(browserChromeLaunchWait)
	for time.Now().Before(deadline) {
		if _, err := resolveChromeWebSocketURL(ctx, t.debugPort); err != nil {
			return true
		}
		if waitForBrowserChromeRetry(ctx, browserChromeSetupRetryDelay) != nil {
			return true
		}
	}
	return true
}

// ensureBrowserAndPage ensures both browser connection and a persistent page exist
func (t *BrowserChromeTool) ensureBrowserAndPage(ctx context.Context) error {
	return t.ensureBrowserAndPageForSession(ctx, "")
}

func (t *BrowserChromeTool) ensureBrowserAndPageForSession(ctx context.Context, sessionID string) error {
	if t.ensureBrowserAndPageOverride != nil {
		return t.ensureBrowserAndPageOverride(ctx)
	}
	var lastErr error
	for attempt := 1; attempt <= browserChromeSetupAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		attemptCtx, cancelAttempt := context.WithTimeout(ctx, browserChromeSetupAttemptTimeout)
		err := t.ensureBrowserAndPageAttemptForSession(attemptCtx, ctx, sessionID)
		cancelAttempt()
		if err == nil {
			return nil
		}
		lastErr = err
		logging.Warn("Chrome setup attempt %d/%d failed: %v", attempt, browserChromeSetupAttempts, err)
		t.dropBrowserConnection()
		if attempt < browserChromeSetupAttempts {
			if err := waitForBrowserChromeRetry(ctx, browserChromeSetupRetryDelay); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("Chrome setup failed after %d attempts: %w", browserChromeSetupAttempts, lastErr)
}

func (t *BrowserChromeTool) ensureBrowserAndPageAttemptForSession(probeCtx, connectionCtx context.Context, sessionID string) error {
	if err := t.ensureBrowser(probeCtx, connectionCtx); err != nil {
		return err
	}

	// Development sites often use self-signed/private-CA certificates. Configure
	// every connection, including already-running agent Chrome, without changing OS trust.
	if err := t.browser.Context(probeCtx).IgnoreCertErrors(true); err != nil {
		return fmt.Errorf("failed to configure Chrome certificate error handling: %w", err)
	}

	if sessionID != "" {
		if targetID := t.sessionTargets[sessionID]; targetID != "" {
			if _, err := (proto.TargetGetTargetInfo{TargetID: targetID}).Call(t.browser.Context(probeCtx)); err == nil {
				if _, err := t.browser.PageFromTarget(targetID); err == nil {
					t.pageTargetID = targetID
					return nil
				}
			}
			delete(t.sessionTargets, sessionID)
		}
	} else if t.pageTargetID != "" {
		if _, err := (proto.TargetGetTargetInfo{TargetID: t.pageTargetID}).Call(t.browser.Context(probeCtx)); err == nil {
			if _, err := t.browser.PageFromTarget(t.pageTargetID); err == nil {
				return nil
			}
		}
		t.pageTargetID = ""
	}

	// Creating a fresh target avoids Target.getTargets, the call that previously
	// left sessions blocked before their action timeout was installed.
	logging.Info("Creating new browser page...")
	target, err := (proto.TargetCreateTarget{URL: "about:blank"}).Call(t.browser.Context(probeCtx))
	if err != nil {
		return fmt.Errorf("failed to create browser page: %w", err)
	}
	t.pageTargetID = target.TargetID
	if _, err := t.browser.PageFromTarget(t.pageTargetID); err != nil {
		t.pageTargetID = ""
		return fmt.Errorf("failed to attach browser page: %w", err)
	}
	if sessionID != "" {
		t.sessionTargets[sessionID] = t.pageTargetID
	}
	logging.Info("Browser page created successfully")
	return nil
}

// CloseSessionPage closes only the Chrome target owned by the specified session.
func (t *BrowserChromeTool) CloseSessionPage(ctx context.Context, sessionID string) error {
	if t == nil || sessionID == "" {
		return nil
	}
	if err := t.acquireOperation(ctx); err != nil {
		return err
	}
	defer t.releaseOperation()

	targetID := t.sessionTargets[sessionID]
	if targetID == "" {
		return nil
	}
	delete(t.sessionTargets, sessionID)
	if err := t.ensureBrowser(ctx, ctx); err != nil {
		return err
	}
	defer t.dropBrowserConnection()
	_, err := (proto.TargetCloseTarget{TargetID: targetID}).Call(t.browser.Context(ctx))
	return err
}

func (t *BrowserChromeTool) clearSessionTarget(sessionID string) {
	if sessionID == "" || t.pageTargetID == "" {
		return
	}
	delete(t.sessionTargets, sessionID)
	t.pageTargetID = ""
}

func (t *BrowserChromeTool) pageForContext(ctx context.Context) (*rod.Page, error) {
	if t.browser == nil || t.pageTargetID == "" {
		return nil, fmt.Errorf("browser page is not initialized")
	}
	page, err := t.browser.Context(ctx).PageFromTarget(t.pageTargetID)
	if err != nil {
		return nil, err
	}
	return page.Context(ctx), nil
}

func (t *BrowserChromeTool) dropBrowserConnection() {
	t.browser = nil
}

func resolveChromeWebSocketURL(ctx context.Context, debugPort string) (string, error) {
	endpoint := fmt.Sprintf("http://127.0.0.1:%s/json/version", debugPort)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("Chrome debug endpoint returned %s", resp.Status)
	}
	var payload struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("failed to decode Chrome debug endpoint: %w", err)
	}
	if payload.WebSocketDebuggerURL == "" {
		return "", fmt.Errorf("Chrome debug endpoint did not provide webSocketDebuggerUrl")
	}
	return payload.WebSocketDebuggerURL, nil
}

func waitForBrowserChromeRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *BrowserChromeTool) launchArgs(binary browserChromeBinary, headless bool) []string {
	userDataDir := t.userDataDir
	if binary.isolated {
		userDataDir = t.headlessUserDataDir
	}
	args := []string{
		"--user-data-dir=" + userDataDir,
		"--remote-debugging-port=" + t.debugPort,
		"--remote-debugging-address=127.0.0.1",
		"--no-first-run",
		"--no-default-browser-check",
	}
	if !binary.isolated {
		args = append(args, "--profile-directory="+t.profileDirectory)
	}
	if !headless {
		return append(args, "--new-window")
	}
	if binary.isolated {
		args = append(args, "--use-mock-keychain")
	}
	if !binary.headlessShell {
		args = append(args, "--headless=new")
	}
	// Keep the agent viewport stable; preview clients only scale encoded frames.
	return append(args, "--window-size=1280,800")
}

func (t *BrowserChromeTool) scheduleIdleShutdown() {
	if t.idleTimer != nil {
		t.idleTimer.Stop()
		t.idleTimer = nil
	}
	if t.idleShutdown <= 0 || (t.launchedProcess == nil && !t.headlessConnected) {
		return
	}
	t.idleTimer = time.AfterFunc(t.idleShutdown, t.shutdownIdleBrowser)
}

// shutdownIdleBrowser stops an idle headless agent browser so no orphan outlives its use.
func (t *BrowserChromeTool) shutdownIdleBrowser() {
	select {
	case t.operationGate <- struct{}{}:
	default:
		return
	}
	defer func() { <-t.operationGate }()

	if t.browser != nil && t.headlessConnected {
		ctx, cancel := context.WithTimeout(context.Background(), browserChromeSetupAttemptTimeout)
		_ = proto.BrowserClose{}.Call(t.browser.Context(ctx))
		cancel()
	}
	if t.launchedProcess != nil {
		_ = t.launchedProcess.Signal(syscall.SIGTERM)
	}
	logging.Info("Stopped idle headless agent Chrome after %s", t.idleShutdown)
	t.launchedProcess = nil
	t.headlessConnected = false
	t.idleTimer = nil
	t.pageTargetID = ""
	clear(t.sessionTargets)
	t.dropBrowserConnection()
}
