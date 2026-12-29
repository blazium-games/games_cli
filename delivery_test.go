package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const fixtureStoreToken = "disposable-store-value"
const fixtureOwnerToken = "disposable-user-login-token"

func TestDistributionOwnerFlow(t *testing.T) {
	loginTestCmd(t, map[string]string{"BLAZIUM_BEARER_TOKEN": fixtureOwnerToken}, "--game", "fixture")
	path := filepath.Join(t.TempDir(), "credential.txt")
	if err := os.WriteFile(path, []byte(fixtureStoreToken), 0600); err != nil {
		t.Fatal(err)
	}
	protectFixture(t, path)
	saved := false
	channel := "dev"
	calls, posts := 0, 0
	redirect := false
	denied := false
	transport := loginRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != defaultAPIURL+"/private/games/fixture/deliveries" || r.Header.Get("Authorization") != "Bearer "+fixtureOwnerToken {
			t.Fatal("unexpected target or authorization")
		}
		response := func(code int, data string) *http.Response {
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}
		}
		if redirect {
			res := response(307, fixtureStoreToken)
			res.Header.Set("Location", "https://other.invalid/never")
			return res, nil
		}
		if r.Method == "GET" {
			return response(200, fmt.Sprintf("{\"success\":true,\"data\":{\"game\":\"fixture\",\"managed\":true,\"settings\":[{\"revision\":7,\"destination\":\"meta\",\"channel\":%q,\"signing\":{\"version\":\"rev\",\"credential\":%t,\"distribution\":{\"app\":\"App ID\",\"file\":\"App secret\"}}}]}}", channel, saved)), nil
		}
		posts++
		var change distributionChange
		if json.NewDecoder(r.Body).Decode(&change) != nil || r.Method != "POST" || change.Version != "rev" || change.Revision != 7 || change.Destination != "meta" {
			t.Fatal("invalid mutation")
		}
		if denied {
			return response(409, fixtureOwnerToken+fixtureStoreToken), nil
		}
		if change.Action == "forget" {
			if change.Details != nil || !saved {
				t.Fatal("unsafe clear")
			}
			saved = false
		} else {
			if change.Details == nil || change.Details.App != "1234" || string(change.Details.File) != fixtureStoreToken || change.Channel != "dev" ||
				(!saved && change.Action != "distribution") || (saved && change.Action != "distribution-replace") {
				t.Fatal("wrong replacement")
			}
			saved = true
		}
		return response(200, "{\"success\":true,\"data\":{\"saved\":true}}"), nil
	})
	run := func(ok bool, op string, flags ...string) {
		t.Helper()
		cmd, _, err := newDeliveryCommand().Find([]string{op})
		if err != nil {
			t.Fatal(err)
		}
		cmd.SetContext(t.Context())
		var b bytes.Buffer
		cmd.SetOut(&b)
		if err = cmd.ParseFlags(append([]string{"--channel", "dev"}, flags...)); err != nil {
			t.Fatal(err)
		}
		err = runDistribution(cmd, "meta", transport)
		if (err == nil) != ok {
			t.Fatalf("unexpected result for %s: %v", op, err)
		}
		for _, value := range []string{fixtureStoreToken, fixtureOwnerToken, path} {
			if strings.Contains(b.String()+fmt.Sprint(err), value) {
				t.Fatal("credential leak")
			}
		}
	}
	push := []string{"--app-id", "1234", "--credential-file", path}
	run(true, "status")
	run(true, "push", push...)
	run(false, "push", push...)
	run(true, "push", append(push, "--replace")...)
	run(false, "remove")
	run(true, "remove", "--confirm")
	if saved || posts != 3 {
		t.Fatal("state")
	}
	channel = "beta"
	run(false, "push", push...)
	if posts != 3 {
		t.Fatal("cross channel")
	}
	channel = "dev"
	denied = true
	run(false, "push", push...)
	if posts != 4 {
		t.Fatal("retry")
	}
	redirect = true
	old := calls
	run(false, "push", push...)
	if calls != old+1 {
		t.Fatal("redirect followed")
	}
	t.Setenv("BLAZIUM_API_URL", "https://other.invalid")
	run(false, "push", push...)
	t.Setenv("BLAZIUM_API_URL", "")
	t.Setenv("BLAZIUM_BEARER_TOKEN", "")
	t.Setenv("BLAZIUM_SECRET_KEY", "upload-only")
	run(false, "push", push...)
	if calls != old+1 {
		t.Fatal("wrong credentials")
	}
}

func TestDistributionFileRestrictions(t *testing.T) {
	dir := t.TempDir()
	for _, item := range []struct{ name, body string }{
		{"key.p12", "test-material"}, {"key.jks", "test-material"}, {"key.txt", "-----BEGIN PRIVATE KEY-----"},
		{"lines.txt", "first\nsecond"}, {"empty", ""}, {"large", strings.Repeat("x", loginMaxFile+1)},
	} {
		path := filepath.Join(dir, item.name)
		if err := os.WriteFile(path, []byte(item.body), 0600); err != nil {
			t.Fatal(err)
		}
		protectFixture(t, path)
		if _, err := readDistributionFile(path, "App secret"); err == nil {
			t.Fatal("invalid file accepted", item.name)
		}
	}
	if runtime.GOOS != "windows" {
		path := filepath.Join(dir, "open")
		if os.WriteFile(path, []byte(fixtureStoreToken), 0600) != nil || os.Chmod(path, 0644) != nil {
			t.Fatal("fixture")
		}
		if _, err := readDistributionFile(path, "App secret"); err == nil {
			t.Fatal("shared file")
		}
	}
}

func TestDistributionRejectsUnrelatedFiles(t *testing.T) {
	for _, tc := range []struct{ name, kind string }{
		{"play.json", "Google Play service account JSON"},
		{"account.json", "AppGallery service account JSON"},
		{"store.p8", "App Store Connect .p8"},
		{"token.pem", "Galaxy Store RSA API key"},
	} {
		path := filepath.Join(t.TempDir(), tc.name)
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		protectFixture(t, path)
		if _, err := readDistributionFile(path, tc.kind); err == nil {
			t.Fatal("unrelated file accepted", tc.kind)
		}
	}
}
