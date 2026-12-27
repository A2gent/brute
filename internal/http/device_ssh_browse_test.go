package http

import (
	"context"
	"errors"
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func fakeDeviceSSHBrowser(out deviceSSHBrowseOutput, gotArgs *[]string, gotStdin *string) deviceSSHBrowser {
	return deviceSSHBrowser{
		resolve: func(_ context.Context, host string, _ int) ([]string, int, string) {
			switch host {
			case "public.example":
				return nil, stdhttp.StatusForbidden, "forbidden"
			case "missing.local":
				return nil, stdhttp.StatusBadGateway, "cannot resolve host"
			}
			return []string{host}, 0, ""
		},
		runSSH: func(_ context.Context, args []string, stdin string) deviceSSHBrowseOutput {
			if gotArgs != nil {
				*gotArgs = args
			}
			if gotStdin != nil {
				*gotStdin = stdin
			}
			return out
		},
	}
}

func TestDeviceSSHBrowseRejectsInvalidInput(t *testing.T) {
	for name, body := range map[string]string{
		"malformed json":    `{`,
		"empty host":        `{"host":"","ssh_user":"deck"}`,
		"option-like host":  `{"host":"-oProxyCommand=id","ssh_user":"deck"}`,
		"missing ssh_user":  `{"host":"10.0.0.5"}`,
		"invalid ssh_user":  `{"host":"10.0.0.5","ssh_user":"deck;id"}`,
		"path with newline": `{"host":"10.0.0.5","ssh_user":"deck","path":"/home/deck\nid"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			(&Server{}).handleDeviceSSHBrowse(rec, httptest.NewRequest(stdhttp.MethodPost, "/devices/ssh/browse", strings.NewReader(body)))
			if rec.Code != stdhttp.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestDeviceSSHBrowseRejectsForeignOriginsAndPublicHosts(t *testing.T) {
	foreign := httptest.NewRequest(stdhttp.MethodPost, "/devices/ssh/browse", strings.NewReader(`{"host":"127.0.0.1","ssh_user":"deck"}`))
	foreign.Header.Set("Origin", "https://evil.example")
	public := httptest.NewRequest(stdhttp.MethodPost, "/devices/ssh/browse", strings.NewReader(`{"host":"8.8.8.8","ssh_user":"deck"}`))
	for name, req := range map[string]*stdhttp.Request{"foreign origin": foreign, "public host": public} {
		rec := httptest.NewRecorder()
		(&Server{}).handleDeviceSSHBrowse(rec, req)
		if rec.Code != stdhttp.StatusForbidden {
			t.Fatalf("%s: status = %d", name, rec.Code)
		}
	}
}

func TestDeviceSSHBrowseRouteIsRegistered(t *testing.T) {
	s := &Server{}
	r := chi.NewRouter()
	s.registerDeviceRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodPost, "/devices/ssh/browse", strings.NewReader(`{"host":""}`)))
	if rec.Code != stdhttp.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestDeviceSSHBrowseParsesAndSortsEntries(t *testing.T) {
	var args []string
	var stdin string
	browser := fakeDeviceSSHBrowser(deviceSSHBrowseOutput{
		stdout: "/home/deck/dev\nZeta\nalpha\n.git\nalpha\n",
	}, &args, &stdin)

	req := deviceSSHBrowseRequest{Host: "steamdeck.local", SSHUser: "deck", Path: "/home/deck/it's"}
	if err := req.normalize(); err != nil {
		t.Fatal(err)
	}
	resp, status, err := browser.browse(context.Background(), req)
	if err != nil || status != stdhttp.StatusOK {
		t.Fatalf("browse failed: status=%d err=%v", status, err)
	}
	if resp.Path != "/home/deck/dev" {
		t.Fatalf("path = %q", resp.Path)
	}
	if len(resp.Entries) != 3 || resp.Entries[0].Name != ".git" || resp.Entries[1].Name != "alpha" || resp.Entries[2].Name != "Zeta" {
		t.Fatalf("entries = %+v", resp.Entries)
	}
	if resp.Entries[1].Path != "/home/deck/dev/alpha" {
		t.Fatalf("entry path = %q", resp.Entries[1].Path)
	}
	if !strings.Contains(stdin, `target='/home/deck/it'\''s'`) {
		t.Fatalf("single quote not escaped in stdin script: %s", stdin)
	}
	if len(args) < 2 || args[len(args)-2] != "sh" || args[len(args)-1] != "-s" {
		t.Fatalf("unexpected ssh args: %v", args)
	}
}

func TestDeviceSSHBrowseMapsErrors(t *testing.T) {
	cases := map[string]struct {
		host       string
		out        deviceSSHBrowseOutput
		wantStatus int
		wantSubstr string
	}{
		"forbidden host": {
			host:       "public.example",
			wantStatus: stdhttp.StatusForbidden,
			wantSubstr: "only LAN",
		},
		"missing directory": {
			host:       "mini",
			out:        deviceSSHBrowseOutput{exitCode: 2, err: errors.New("exit status 2")},
			wantStatus: stdhttp.StatusBadRequest,
			wantSubstr: "directory not found",
		},
		"permission denied": {
			host:       "mini",
			out:        deviceSSHBrowseOutput{exitCode: 255, stderr: "deck@mini: Permission denied (publickey).", err: errors.New("exit status 255")},
			wantStatus: stdhttp.StatusForbidden,
			wantSubstr: "SSH permission denied",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := deviceSSHBrowseRequest{Host: tc.host, SSHUser: "deck", Path: "/missing"}
			if err := req.normalize(); err != nil {
				t.Fatal(err)
			}
			_, status, err := fakeDeviceSSHBrowser(tc.out, nil, nil).browse(context.Background(), req)
			if status != tc.wantStatus || err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("got status=%d err=%v, want status=%d substr=%q", status, err, tc.wantStatus, tc.wantSubstr)
			}
		})
	}
}

func TestDeviceSSHBrowseScriptSucceedsWhenLastEntryIsFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".zshrc"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-s")
	cmd.Stdin = strings.NewReader(buildDeviceSSHBrowseScript(dir))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("script failed: %v", err)
	}
	resp, err := parseDeviceSSHBrowseStdout(string(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Entries) != 1 || resp.Entries[0].Name != "project" {
		t.Fatalf("entries = %+v", resp.Entries)
	}
}
