package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGitHelperKeepsDeviceGrantPrivate(t *testing.T) {
	p := gitProfile{GameID: "6ba7b810-9dad-11d1-80b4-00c04fd430c8", Token: "only-for-api", Expires: time.Now().Add(time.Hour)}
	old := loginHTTPClient
	defer func() { loginHTTPClient = old }()
	calls := 0
	loginHTTPClient = func() *http.Client {
		return &http.Client{Transport: gitTestTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != defaultAPIURL+"/public/source/client" {
				t.Fatal("unexpected host")
			}
			w := httptest.NewRecorder()
			io.WriteString(w, `{"success":true,"data":{"password":"bgg_test_git_token","expiry":4000000000}}`)
			return w.Result(), nil
		})}
	}
	var out strings.Builder
	for _, raw := range []string{"https\nhost=other.example\npath=games/" + p.GameID + ".git", "http\nhost=" + gitHost + "\npath=games/" + p.GameID + ".git", "https\nhost=" + gitHost + "\npath=games/other.git"} {
		if err := gitHelper(context.Background(), p, "get", strings.NewReader("protocol="+raw+"\n\n"), &out); err != nil {
			t.Fatal(err)
		}
	}
	if out.Len() != 0 || calls != 0 {
		t.Fatal("unexpected credential exchange")
	}
	request := "protocol=https\nhost=" + gitHost + "\npath=games/" + p.GameID + ".git/info/lfs\n\n"
	if err := gitHelper(context.Background(), p, "get", strings.NewReader(request), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "password=bgg_test_git_token") || strings.Contains(out.String(), p.Token) || calls != 1 {
		t.Fatal("invalid helper response")
	}
}

type gitTestTransport func(*http.Request) (*http.Response, error)

func (f gitTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestGitApprovalURL(t *testing.T) {
	if checkLoginBrowserURL("https://blazium.games/edit/real-game/source") != nil {
		t.Fatal("approval blocked")
	}
	for _, u := range []string{"https://blazium.games.example/edit/a/source", "https://blazium.games/edit/a/../source", "https://blazium.games/edit/a/source?q=1"} {
		if checkLoginBrowserURL(u) == nil {
			t.Fatal("unexpected URL")
		}
	}
}
