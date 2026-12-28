package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestGitRetryMessages(t *testing.T) {
	const busy = `{"success":false,"error":{"code":4295,"message":"private-data"}}`
	const rate = `{"success":false,"error":{"code":4290,"message":"private-data"}}`
	for _, tc := range []struct {
		name, path, body, after string
		code, wait              int
		message, hint           string
	}{
		{"status", "client", busy, "3", 4295, 3, "repository is busy", "Git or LFS transfers"},
		{"create", "client", busy, "bad", 4295, 3, "repository is busy", "3 seconds"},
		{"device", "device", rate, "60", 4290, 60, "Too many Git requests", "a minute"},
		{"poll", "token", rate, "17", 4290, 17, "Too many Git requests", "17 seconds"},
		{"proxy", "client", "<html>private-data</html>", "", 0, 60, "Too many Git requests", "a minute"},
		{"helper", "client", rate, "1", 4290, 1, "Too many Git requests", "one second"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := loginHTTPClient
			t.Cleanup(func() { loginHTTPClient = old })
			calls := 0
			loginHTTPClient = func() *http.Client {
				return &http.Client{Transport: gitTestTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					if r.URL.String() != defaultAPIURL+"/public/source/"+tc.path {
						t.Fatal("unexpected endpoint")
					}
					w := httptest.NewRecorder()
					w.Header().Set("Retry-After", tc.after)
					w.WriteHeader(429)
					io.WriteString(w, tc.body)
					return w.Result(), nil
				})}
			}
			ctx := context.Background()
			p := gitProfile{GameID: "6ba7b810-9dad-11d1-80b4-00c04fd430c8", Token: "private-data", Expires: time.Now().Add(time.Hour)}
			var err error
			switch tc.name {
			case "helper":
				var out strings.Builder
				in := "protocol=https\nhost=" + gitHost + "\npath=games/" + p.GameID + ".git/info/lfs\n\n"
				err = gitHelper(ctx, p, "get", strings.NewReader(in), &out)
				if out.Len() != 0 {
					t.Fatal("credential emitted on failure")
				}
			case "create", "status":
				_, err = p.call(ctx, tc.name)
			default:
				_, err = gitAPI(ctx, tc.path, nil, p.Token)
			}
			var ae *apiError
			if calls != 1 || !errors.As(err, &ae) || exitCode(err) != exitAPI || !strings.Contains(err.Error(), tc.message) || !strings.Contains(err.Error(), tc.hint) {
				t.Fatalf("unexpected retry response: %v (%d calls)", err, calls)
			}
			buf := captureOutput(t, true)
			emitError(err)
			var reply map[string]any
			if json.Unmarshal(buf.Bytes(), &reply) != nil || reply["code"] != float64(tc.code) || reply["status"] != float64(429) ||
				reply["retry_after_seconds"] != float64(tc.wait) || reply["hint"] != ae.hint() || strings.Contains(buf.String(), "private-data") {
				t.Fatal("incorrect or unsafe JSON error")
			}
		})
	}
}

func TestGitRetryDoesNotChangeOtherErrors(t *testing.T) {
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/public/source/client", 403}, {loginStartPath, 429},
	} {
		client := &http.Client{Transport: gitTestTransport(func(*http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			w.WriteHeader(tc.status)
			io.WriteString(w, `{"success":false,"error":{"code":4295,"message":"original message"}}`)
			return w.Result(), nil
		})}
		_, _, err := loginPost(context.Background(), client, tc.path, nil, "")
		var ae *apiError
		if !errors.As(err, &ae) || ae.RetryAfterSeconds != 0 || ae.Message != "original message" {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestGitTransferDiagnostics(t *testing.T) {
	var d gitDiagnostics
	d.Write([]byte("failed to update branch 429, exit status 128"))
	if d.retry != nil {
		t.Fatal("unrelated failure was reclassified")
	}
	d.Write([]byte("RPC failed; HTTP 429 curl 22\n"))
	if d.retry == nil || d.retry.Code != 0 || !strings.Contains(d.retry.Message, "may be busy") {
		t.Fatal("missing neutral fallback")
	}
	d.Write([]byte("batch response: A transfer is in prog"))
	d.Write([]byte("ress. Retry shortly.\n"))
	if d.retry.Code != 4295 {
		t.Fatal("missed split busy message")
	}
	d = gitDiagnostics{}
	d.Write([]byte("remote: Too many authentication attempts. Retry in a minute."))
	if d.retry == nil || d.retry.Code != 4290 {
		t.Fatal("missed rate limit")
	}
}

func TestGitTransferBusy(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "A transfer is in progress. Retry shortly.", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	t.Setenv("GIT_CONFIG_GLOBAL", t.TempDir()+"/empty")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("NO_PROXY", "127.0.0.1")
	var diag strings.Builder
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetErr(&diag)
	cmd.SetIn(strings.NewReader(""))
	err := runGit(cmd, t.TempDir(), "ls-remote", srv.URL+"/game.git")
	var ae *apiError
	if !errors.As(err, &ae) || ae.Code != 4295 || !strings.Contains(diag.String(), "A transfer is in progress.") {
		t.Fatalf("git error: %v, stderr %q", err, diag.String())
	}
}
