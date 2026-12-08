package integrationtools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const googleChromeExecutable = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"

// browserChromeBinary describes the executable used to launch agent Chrome.
// An isolated binary is not registered with LaunchServices as com.google.Chrome,
// so an orphaned agent instance can never capture Dock clicks or `open -a "Google Chrome"`.
type browserChromeBinary struct {
	path          string
	isolated      bool
	headlessShell bool
}

type browserChromeBinaryLookup struct {
	home     string
	getenv   func(string) string
	lookPath func(string) (string, error)
	isFile   func(string) bool
	glob     func(string) ([]string, error)
}

func defaultBrowserChromeBinaryLookup() browserChromeBinaryLookup {
	home, _ := os.UserHomeDir()
	return browserChromeBinaryLookup{
		home:     home,
		getenv:   os.Getenv,
		lookPath: exec.LookPath,
		isFile:   isExecutableFile,
		glob:     filepath.Glob,
	}
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func resolveBrowserChromeBinary(headless bool, lookup browserChromeBinaryLookup) browserChromeBinary {
	if !headless {
		return browserChromeBinary{path: googleChromeExecutable}
	}
	if lookup.getenv == nil {
		lookup = defaultBrowserChromeBinaryLookup()
	}
	for _, candidate := range lookup.headlessCandidates() {
		if candidate == "" || candidate == googleChromeExecutable || !lookup.isFile(candidate) {
			continue
		}
		return browserChromeBinary{
			path:          candidate,
			isolated:      true,
			headlessShell: filepath.Base(candidate) == "chrome-headless-shell",
		}
	}
	return browserChromeBinary{path: googleChromeExecutable}
}

func (l browserChromeBinaryLookup) headlessCandidates() []string {
	var candidates []string
	if explicit := strings.TrimSpace(l.getenv("CHROME_HEADLESS_PATH")); explicit != "" {
		candidates = append(candidates, explicit)
	}
	if path, err := l.lookPath("chrome-headless-shell"); err == nil {
		candidates = append(candidates, path)
	}
	candidates = append(candidates, l.globNewestFirst(
		filepath.Join(l.home, ".cache", "puppeteer", "chrome-headless-shell", "*", "chrome-headless-shell-mac-*", "chrome-headless-shell"),
		filepath.Join(l.home, "Library", "Caches", "ms-playwright", "chromium_headless_shell-*", "chrome-headless-shell-mac-*", "chrome-headless-shell"),
	)...)
	candidates = append(candidates, "/Applications/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing")
	candidates = append(candidates, l.globNewestFirst(
		filepath.Join(l.home, ".cache", "puppeteer", "chrome", "*", "chrome-mac-*", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"),
		filepath.Join(l.home, "Library", "Caches", "ms-playwright", "chromium-*", "chrome-mac-*", "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing"),
	)...)
	candidates = append(candidates, "/Applications/Chromium.app/Contents/MacOS/Chromium")
	return candidates
}

func (l browserChromeBinaryLookup) globNewestFirst(patterns ...string) []string {
	var matches []string
	for _, pattern := range patterns {
		found, err := l.glob(pattern)
		if err != nil {
			continue
		}
		sort.SliceStable(found, func(i, j int) bool {
			return versionKeyGreater(found[i], found[j])
		})
		matches = append(matches, found...)
	}
	return matches
}

func versionKeyGreater(a, b string) bool {
	ka, kb := versionNumbers(a), versionNumbers(b)
	for i := 0; i < len(ka) && i < len(kb); i++ {
		if ka[i] != kb[i] {
			return ka[i] > kb[i]
		}
	}
	if len(ka) != len(kb) {
		return len(ka) > len(kb)
	}
	return a > b
}

func versionNumbers(path string) []int {
	var numbers []int
	current := -1
	for _, r := range path {
		if r >= '0' && r <= '9' {
			if current < 0 {
				current = 0
			}
			current = current*10 + int(r-'0')
			continue
		}
		if current >= 0 {
			numbers = append(numbers, current)
			current = -1
		}
	}
	if current >= 0 {
		numbers = append(numbers, current)
	}
	return numbers
}

// debugPortOwnerExecutable returns the executable path of the process listening on the debug port.
func debugPortOwnerExecutable(ctx context.Context, debugPort string) string {
	out, err := exec.CommandContext(ctx, "lsof", "-nP", "-iTCP:"+debugPort, "-sTCP:LISTEN", "-t").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return ""
	}
	if _, err := strconv.Atoi(fields[0]); err != nil {
		return ""
	}
	comm, err := exec.CommandContext(ctx, "ps", "-p", fields[0], "-o", "comm=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(comm))
}
