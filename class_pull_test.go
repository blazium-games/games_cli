package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// pullFixture plays the class routes and the storage host.
type pullFixture struct {
	t     *testing.T
	view  map[string]any
	files map[string]string
	calls []string
}

func (f *pullFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, ContentLength: int64(len(body)), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	if r.URL.Host == "storage.example" {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Access-Token") != "" {
			f.t.Error("a credential was sent to storage")
		}
		return reply(200, f.files[strings.TrimPrefix(r.URL.Path, "/")])
	}
	if r.Header.Get("Authorization") != "Bearer "+classFixtureUser {
		return nil, errors.New("no session")
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/private/classes/class_blue/builds")
	if r.Method == http.MethodPost {
		return reply(200, classFixtureJSON(map[string]any{"url": "https://storage.example" + path}))
	}
	return reply(200, classFixtureJSON(f.view))
}

func runClassPull(t *testing.T, f *pullFixture, args ...string) (string, int) {
	t.Helper()
	for _, k := range []string{"BLAZIUM_ACCESS_TOKEN", "BLAZIUM_SECRET_KEY", "BLAZIUM_BEARER_TOKEN", "BLAZIUM_GAME_UID", "BLAZIUM_API_URL", "BLAZIUM_UPLOAD_URL"} {
		t.Setenv(k, "")
	}
	t.Setenv("BLAZIUM_USER_TOKEN", classFixtureUser)
	oldOut, oldErr, oldJSON := stdout, stderr, jsonOutput
	defer func() { stdout, stderr, jsonOutput = oldOut, oldErr, oldJSON }()
	var out strings.Builder
	stdout, stderr, jsonOutput = &out, &out, wantsJSON(args)
	root := &cobra.Command{Use: "chauffeur", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().BoolVar(&jsonOutput, "json", false, "JSON")
	root.AddCommand(newClassCommand(f))
	root.SetArgs(append([]string{"class", "pull"}, args...))
	code := exitCode(root.Execute())
	return out.String(), code
}

func sumOf(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func pullClassView(milestone string) map[string]any {
	file := func(uid, name, body, state string) map[string]any {
		return map[string]any{"uid": uid, "filename": name, "checksum": sumOf(body), "os": "windows", "state": state}
	}
	return map[string]any{"class": "class_blue", "milestone": milestone, "projects": []any{
		map[string]any{"project": "p1", "team": "Blue team", "version": "1.2", "files": []any{file("f1", "game.zip", "one", "ready"), file("f2", "web.zip", "", "browser")}},
		map[string]any{"project": "p2", "team": "../../x", "version": "..", "files": []any{file("f3", "game.zip", "two", "ready")}},
		map[string]any{"project": "p3", "team": "", "version": "", "files": []any{}},
	}}
}

func TestClassPullSavesEveryTeam(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "class")
	f := &pullFixture{t: t, view: pullClassView(""), files: map[string]string{"f1": "one", "f3": "two"}}
	if text, code := runClassPull(t, f, "class_blue", "--dir", dir, "--quiet"); code != 0 {
		t.Fatal(code, text)
	}
	for path, want := range map[string]string{"Blue-team-p1/v-1.2/game.zip": "one", "x-p2/v-build/game.zip": "two"} {
		if got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path))); err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", path, got, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Dir(dir)); len(entries) != 1 {
		t.Fatal("a file was written outside the folder")
	}
	// The second run keeps the files and asks for no download link.
	f.calls = nil
	text, code := runClassPull(t, f, "class_blue", "--dir", dir, "--json")
	var out struct {
		OK    bool
		Teams []classPullResult
	}
	if code != 0 || json.Unmarshal([]byte(text), &out) != nil || !out.OK || len(out.Teams) != 3 || len(f.calls) != 1 {
		t.Fatal(code, text, f.calls)
	}
	if out.Teams[0].Files[0].Status != "kept" || out.Teams[0].Files[1].Status != "skipped" || out.Teams[2].Status != "none" {
		t.Fatal(text)
	}
}

func TestClassPullOfAMilestone(t *testing.T) {
	f := &pullFixture{t: t, view: pullClassView("12"), files: map[string]string{"f1": "one", "f3": "two"}}
	if text, code := runClassPull(t, f, "class_blue", "--milestone", "12", "--dir", t.TempDir(), "--quiet"); code != 0 {
		t.Fatal(code, text)
	}
	for _, call := range f.calls {
		if strings.Contains(call, "/api/") && !strings.HasSuffix(call, "?milestone=12") {
			t.Fatal(call)
		}
	}
	for _, bad := range []string{"0", "x", "-1", "012"} {
		f.calls = nil
		if _, code := runClassPull(t, f, "class_blue", "--milestone", bad, "--dir", t.TempDir()); code == 0 || len(f.calls) != 0 {
			t.Fatal(bad)
		}
	}
	// A server that ignores the milestone must not look like a hand-in download.
	f.view = pullClassView("")
	if _, code := runClassPull(t, f, "class_blue", "--milestone", "12", "--dir", t.TempDir()); code == 0 {
		t.Fatal("accepted a reply without the milestone")
	}
}

func TestClassPullReportsWhatItCouldNotSave(t *testing.T) {
	dir := t.TempDir()
	f := &pullFixture{t: t, view: pullClassView(""), files: map[string]string{"f1": "changed", "f3": "two"}}
	text, code := runClassPull(t, f, "class_blue", "--dir", dir, "--json")
	if code != 2 || !strings.Contains(text, `"failed":1`) && !strings.Contains(text, `"failed": 1`) {
		t.Fatal(code, text)
	}
	if _, err := os.Stat(filepath.Join(dir, "Blue-team-p1", "v-1.2", "game.zip")); !os.IsNotExist(err) {
		t.Fatal("kept a file with the wrong checksum")
	}
	if _, err := os.Stat(filepath.Join(dir, "x-p2", "v-build", "game.zip")); err != nil {
		t.Fatal("one failed file stopped the others")
	}
	for _, state := range []string{"scanning", "rejected"} {
		f.view["projects"] = []any{map[string]any{"project": "p1", "team": "a@b.example", "version": "1", "files": []any{map[string]any{"uid": "f1", "filename": "game.zip", "state": state}}}}
		f.calls = nil
		text, code := runClassPull(t, f, "class_blue", "--dir", dir)
		if code != 2 || len(f.calls) != 1 || strings.Contains(text, "b.example") {
			t.Fatal(state, code, text, f.calls)
		}
	}
}
