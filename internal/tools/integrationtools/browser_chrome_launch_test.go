package integrationtools

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestBrowserChromeLaunchArgsFixHeadlessWindowSize(t *testing.T) {
	tool := &BrowserChromeTool{userDataDir: "/tmp/debug", profileDirectory: "ChromeAgent", debugPort: "9223"}
	chrome := browserChromeBinary{path: googleChromeExecutable}
	for _, headless := range []bool{false, true} {
		args := tool.launchArgs(chrome, headless)
		if slices.Contains(args, "--headless=new") != headless || slices.Contains(args, "--window-size=1280,800") != headless {
			t.Fatalf("headless=%v: unexpected launch args %v", headless, args)
		}
		if slices.Contains(args, "--new-window") == headless {
			t.Fatalf("headless=%v: --new-window must only open visible windows: %v", headless, args)
		}
		for _, arg := range []string{"--user-data-dir=/tmp/debug", "--profile-directory=ChromeAgent", "--remote-debugging-port=9223", "--remote-debugging-address=127.0.0.1"} {
			if !slices.Contains(args, arg) {
				t.Fatalf("missing %q in %v", arg, args)
			}
		}
	}
}

func TestBrowserChromeLaunchArgsIsolatedHeadlessUsesOwnProfile(t *testing.T) {
	tool := &BrowserChromeTool{userDataDir: "/tmp/debug", headlessUserDataDir: "/tmp/debugHeadless", profileDirectory: "ChromeAgent", debugPort: "9223"}
	args := tool.launchArgs(browserChromeBinary{path: "/x/chrome-headless-shell", isolated: true, headlessShell: true}, true)
	for _, arg := range []string{"--user-data-dir=/tmp/debugHeadless", "--use-mock-keychain", "--window-size=1280,800"} {
		if !slices.Contains(args, arg) {
			t.Fatalf("missing %q in %v", arg, args)
		}
	}
	for _, arg := range []string{"--user-data-dir=/tmp/debug", "--profile-directory=ChromeAgent", "--new-window", "--headless=new"} {
		if slices.Contains(args, arg) {
			t.Fatalf("unexpected %q in %v", arg, args)
		}
	}
}

func fakeBinaryLookup(existing ...string) browserChromeBinaryLookup {
	return browserChromeBinaryLookup{
		home:     "/home/u",
		getenv:   func(string) string { return "" },
		lookPath: func(string) (string, error) { return "", errors.New("not found") },
		isFile:   func(path string) bool { return slices.Contains(existing, path) },
		glob: func(pattern string) ([]string, error) {
			var out []string
			for _, path := range existing {
				if ok, _ := filepath.Match(pattern, path); ok {
					out = append(out, path)
				}
			}
			return out, nil
		},
	}
}

func TestResolveBrowserChromeBinaryPrefersNewestHeadlessShell(t *testing.T) {
	older := "/home/u/Library/Caches/ms-playwright/chromium_headless_shell-999/chrome-headless-shell-mac-arm64/chrome-headless-shell"
	newer := "/home/u/Library/Caches/ms-playwright/chromium_headless_shell-1208/chrome-headless-shell-mac-arm64/chrome-headless-shell"
	cft := "/home/u/Library/Caches/ms-playwright/chromium-1208/chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"
	got := resolveBrowserChromeBinary(true, fakeBinaryLookup(older, newer, cft, googleChromeExecutable))
	if got.path != newer || !got.isolated || !got.headlessShell {
		t.Fatalf("unexpected binary %+v", got)
	}
}

func TestResolveBrowserChromeBinaryFallsBackToChromeForTesting(t *testing.T) {
	cft := "/home/u/Library/Caches/ms-playwright/chromium-1208/chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"
	got := resolveBrowserChromeBinary(true, fakeBinaryLookup(cft, googleChromeExecutable))
	if got.path != cft || !got.isolated || got.headlessShell {
		t.Fatalf("unexpected binary %+v", got)
	}
}

func TestResolveBrowserChromeBinaryHonoursExplicitPath(t *testing.T) {
	lookup := fakeBinaryLookup("/opt/shell/chrome-headless-shell")
	lookup.getenv = func(key string) string {
		if key == "CHROME_HEADLESS_PATH" {
			return "/opt/shell/chrome-headless-shell"
		}
		return ""
	}
	if got := resolveBrowserChromeBinary(true, lookup); got.path != "/opt/shell/chrome-headless-shell" || !got.isolated {
		t.Fatalf("unexpected binary %+v", got)
	}
}

func TestResolveBrowserChromeBinaryUsesGoogleChromeForVisibleWindowsAndAsLastResort(t *testing.T) {
	shell := "/home/u/Library/Caches/ms-playwright/chromium_headless_shell-1208/chrome-headless-shell-mac-arm64/chrome-headless-shell"
	if got := resolveBrowserChromeBinary(false, fakeBinaryLookup(shell)); got.path != googleChromeExecutable || got.isolated {
		t.Fatalf("visible mode must use Google Chrome, got %+v", got)
	}
	if got := resolveBrowserChromeBinary(true, fakeBinaryLookup(googleChromeExecutable)); got.path != googleChromeExecutable || got.isolated {
		t.Fatalf("expected Google Chrome fallback, got %+v", got)
	}
}

func TestBrowserChromeIdleShutdownSkipsVisibleChrome(t *testing.T) {
	tool := NewBrowserChromeTool(t.TempDir())
	tool.idleShutdown = time.Millisecond
	tool.scheduleIdleShutdown()
	if tool.idleTimer != nil {
		t.Fatal("idle shutdown must not be armed without an agent headless browser")
	}
	tool.headlessConnected = true
	tool.scheduleIdleShutdown()
	if tool.idleTimer == nil {
		t.Fatal("idle shutdown must be armed for an agent headless browser")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if err := tool.acquireOperation(t.Context()); err != nil {
			t.Fatal(err)
		}
		done := !tool.headlessConnected
		<-tool.operationGate
		if done {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("idle shutdown did not run")
}
