package http

import (
	"context"
	"errors"
	"net"
	stdhttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func fakeDeviceAccessProber(dialErr error, sshStderr string, sshErr error, sshArgs *[]string) deviceAccessProber {
	return deviceAccessProber{
		resolve: func(_ context.Context, host string, _ int) ([]string, int, string) {
			switch host {
			case "public.example":
				return nil, stdhttp.StatusForbidden, "forbidden"
			case "missing.local":
				return nil, stdhttp.StatusBadGateway, "cannot resolve host"
			}
			return []string{host}, 0, ""
		},
		dial: func(context.Context, []string) (net.Conn, error) {
			if dialErr != nil {
				return nil, dialErr
			}
			client, server := net.Pipe()
			_ = server.Close()
			return client, nil
		},
		runSSH: func(_ context.Context, args []string) (string, error) {
			if sshArgs != nil {
				*sshArgs = args
			}
			return sshStderr, sshErr
		},
	}
}

func TestDeviceAccessRejectsInvalidInput(t *testing.T) {
	for name, body := range map[string]string{
		"malformed json":     `{`,
		"empty host":         `{"host":"","vnc_port":5900}`,
		"option-like host":   `{"host":"-oProxyCommand=id","vnc_port":5900}`,
		"host with space":    `{"host":"a b","vnc_port":5900}`,
		"host with user":     `{"host":"root@a","vnc_port":5900}`,
		"bad vnc host":       `{"host":"127.0.0.1","vnc_host":"-x","vnc_port":5900}`,
		"port out of range":  `{"host":"127.0.0.1","vnc_port":70000}`,
		"option-like user":   `{"host":"127.0.0.1","vnc_port":5900,"ssh_user":"-oProxyCommand=id"}`,
		"user with space":    `{"host":"127.0.0.1","vnc_port":5900,"ssh_user":"a b"}`,
		"user with at":       `{"host":"127.0.0.1","vnc_port":5900,"ssh_user":"a@b"}`,
		"user with newline":  `{"host":"127.0.0.1","vnc_port":5900,"ssh_user":"a\nb"}`,
		"user with metachar": `{"host":"127.0.0.1","vnc_port":5900,"ssh_user":"a;id"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			(&Server{}).handleDeviceAccess(rec, httptest.NewRequest(stdhttp.MethodPost, "/devices/access", strings.NewReader(body)))
			if rec.Code != stdhttp.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestDeviceAccessRejectsForeignOriginsAndPublicHosts(t *testing.T) {
	foreign := httptest.NewRequest(stdhttp.MethodPost, "/devices/access", strings.NewReader(`{"host":"127.0.0.1","vnc_port":1}`))
	foreign.Header.Set("Origin", "https://evil.example")
	public := httptest.NewRequest(stdhttp.MethodPost, "/devices/access", strings.NewReader(`{"host":"8.8.8.8","vnc_port":5900,"ssh_user":"me"}`))
	for name, req := range map[string]*stdhttp.Request{"foreign origin": foreign, "public host": public} {
		rec := httptest.NewRecorder()
		(&Server{}).handleDeviceAccess(rec, req)
		if rec.Code != stdhttp.StatusForbidden {
			t.Fatalf("%s: status = %d", name, rec.Code)
		}
	}
}

func TestDeviceAccessRouteIsRegistered(t *testing.T) {
	s := &Server{}
	r := chi.NewRouter()
	s.registerDeviceRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodPost, "/devices/access", strings.NewReader(`{"host":""}`)))
	if rec.Code != stdhttp.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestDeviceAccessMapsProbeResults(t *testing.T) {
	failed := errors.New("exit status 255")
	for name, tc := range map[string]struct {
		req       deviceAccessRequest
		dialErr   error
		sshStderr string
		sshErr    error
		want      deviceAccessResponse
	}{
		"both ok":         {req: deviceAccessRequest{Host: "mini", SSHUser: "me"}, want: deviceAccessResponse{VNC: "ok", SSH: "ok"}},
		"no ssh user":     {req: deviceAccessRequest{Host: "mini"}, want: deviceAccessResponse{VNC: "ok", SSH: "not_configured"}},
		"key denied":      {req: deviceAccessRequest{Host: "mini", SSHUser: "me"}, sshStderr: "me@mini: Permission denied (publickey).", sshErr: failed, want: deviceAccessResponse{VNC: "ok", SSH: "denied"}},
		"both down":       {req: deviceAccessRequest{Host: "mini", SSHUser: "me"}, dialErr: errors.New("refused"), sshStderr: "ssh: connect to host mini port 22: Connection refused", sshErr: failed, want: deviceAccessResponse{VNC: "unreachable", SSH: "unreachable"}},
		"unresolved host": {req: deviceAccessRequest{Host: "missing.local", SSHUser: "me"}, want: deviceAccessResponse{VNC: "unreachable", SSH: "unreachable"}},
		"own vnc host":    {req: deviceAccessRequest{Host: "mini", VNCHost: "missing.local", SSHUser: "me"}, want: deviceAccessResponse{VNC: "unreachable", SSH: "ok"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.req.normalize(); err != nil {
				t.Fatal(err)
			}
			got, err := fakeDeviceAccessProber(tc.dialErr, tc.sshStderr, tc.sshErr, nil).probe(context.Background(), tc.req)
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestDeviceAccessNeverRunsSSHAgainstForbiddenHost(t *testing.T) {
	var args []string
	_, err := fakeDeviceAccessProber(nil, "", nil, &args).probe(context.Background(), deviceAccessRequest{Host: "public.example", VNCHost: "mini", VNCPort: 5900, SSHUser: "me"})
	if !errors.Is(err, errDeviceAccessTargetForbidden) || args != nil {
		t.Fatalf("err = %v, args = %v", err, args)
	}
}

func TestDeviceAccessSSHArguments(t *testing.T) {
	var args []string
	if _, err := fakeDeviceAccessProber(nil, "", nil, &args).probe(context.Background(), deviceAccessRequest{Host: "mini", VNCHost: "mini", VNCPort: 5900, SSHUser: "me"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=accept-new", "-p", "22", "--", "me@mini", "true"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %q", args)
	}
}
