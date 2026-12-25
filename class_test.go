package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

type classFixture struct {
	status    int
	body, url string
	calls     int
}

const classFixtureUser = "fixture-session-only"

func (f *classFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	f.url = r.URL.String()
	if r.Method != "GET" || r.Body != nil || r.Header.Get("Authorization") != "Bearer "+classFixtureUser ||
		r.Header.Get("X-Game-UID") != "" || r.Header.Get("X-Access-Token") != "" || r.Header.Get("X-Secret-Key") != "" || r.Header.Get("Cookie") != "" || !strings.HasPrefix(f.url, defaultAPIURL+"/private/") {
		return nil, errors.New("unexpected credential or route")
	}
	if f.status == 0 {
		return nil, errors.New("sensitive transport detail " + classFixtureUser)
	}
	h := http.Header{}
	if f.status == 302 {
		h.Set("Location", defaultAPIURL+"/private/schools")
	}
	return &http.Response{StatusCode: f.status, Header: h, Body: io.NopCloser(strings.NewReader(f.body)), Request: r}, nil
}

// Exercise Cobra's inherited flags and the same output and error paths as main.
func runClassFixture(t *testing.T, f http.RoundTripper, env map[string]string, args ...string) (string, int) {
	t.Helper()
	for _, k := range []string{"BLAZIUM_USER_TOKEN", "BLAZIUM_ACCESS_TOKEN", "BLAZIUM_SECRET_KEY", "BLAZIUM_BEARER_TOKEN", "BLAZIUM_GAME_UID", "BLAZIUM_API_URL", "BLAZIUM_UPLOAD_URL"} {
		t.Setenv(k, "")
	}
	t.Setenv("BLAZIUM_USER_TOKEN", classFixtureUser)
	for k, v := range env {
		t.Setenv(k, v)
	}
	oldOut, oldErr, oldJSON := stdout, stderr, jsonOutput
	defer func() { stdout, stderr, jsonOutput = oldOut, oldErr, oldJSON }()
	var out, diag bytes.Buffer
	stdout, stderr = &out, &diag
	root := &cobra.Command{Use: "chauffeur", SilenceUsage: true, SilenceErrors: true}
	pf := root.PersistentFlags()
	pf.BoolVar(&jsonOutput, "json", false, "JSON")
	pf.Bool("secret-stdin", false, "stdin")
	for _, k := range []string{"access", "secret", "game", "url", "upload"} {
		pf.String(k, "", "unused")
	}
	root.AddCommand(newClassCommand(f))
	root.SetOut(&out)
	root.SetErr(&diag)
	root.SetArgs(append([]string{"class"}, args...))
	jsonOutput = wantsJSON(args)
	err := root.Execute()
	if err != nil {
		reportCommandError(err)
	}
	text := out.String() + diag.String()
	for _, x := range []string{classFixtureUser, "hidden-value", "example.invalid", "sensitive transport detail", "\x1b", "\u202e"} {
		if strings.Contains(text, x) {
			t.Fatal("private data was printed")
		}
	}
	if wantsJSON(args) && (!json.Valid(out.Bytes()) || diag.Len() != 0) {
		t.Fatal("expected exactly one JSON result on stdout")
	}
	if err != nil && !wantsJSON(args) && out.Len() != 0 {
		t.Fatal("partial summary on error")
	}
	return text, exitCode(err)
}

func classFixtureJSON(data any) string {
	raw, _ := json.Marshal(map[string]any{"success": true, "data": data})
	return string(raw)
}

func classFixtureBoard() string {
	var projects []any
	for i := 1; i <= 40; i++ {
		entries := []any{}
		for j, total := range []int{40, 27, 0} {
			if i <= total {
				entries = append(entries, map[string]any{"milestone": fmt.Sprint(6 + j), "receipt": fmt.Sprintf("hidden-value-%d-%d", i, j), "submitted_at": "2026-05-01T20:50:00Z", "late": i <= j*3, "comments": "hidden-value"})
			}
		}
		// A shared or unassigned team label must not merge projects.
		projects = append(projects, map[string]any{"uid": fmt.Sprintf("hidden-value-%d", i), "team": []string{"", "hidden-value"}[i%2], "name": "hidden-value", "submissions": entries, "upload": map[string]any{"last_at": "2026-05-03T12:30:00Z"}})
	}
	return classFixtureJSON(map[string]any{"roster": "hidden-value", "projects": projects, "milestones": []any{
		map[string]string{"uid": "6", "title": "hidden-value", "due_date": "2026-05-10"},
		map[string]string{"uid": "7", "title": "hidden-value", "due_date": "2026-05-18"},
		map[string]string{"uid": "8", "title": "hidden-value", "due_date": ""},
	}})
}

func TestClassBoardSummary(t *testing.T) {
	f := &classFixture{status: 200, body: classFixtureBoard()}
	text, code := runClassFixture(t, f, nil, "status", "class_blue", "--json")
	if code != 0 || f.calls != 1 || f.url != defaultAPIURL+"/private/schools/project-board?class=class_blue" {
		t.Fatal("wrong board request")
	}
	var reply struct {
		OK         bool
		ClassUID   string `json:"class_uid"`
		Projects   int
		Milestones []classCount
	}
	if json.Unmarshal([]byte(text), &reply) != nil || !reply.OK || reply.ClassUID != "class_blue" || reply.Projects != 40 || len(reply.Milestones) != 3 {
		t.Fatal("invalid board result")
	}
	for i, want := range []classCount{{"6", "2026-05-10", 40, 0, 0}, {"7", "2026-05-18", 27, 3, 13}, {"8", "", 0, 0, 40}} {
		if reply.Milestones[i] != want {
			t.Fatal("incorrect submission counts", i)
		}
	}
	text, code = runClassFixture(t, f, nil, "status", "class_blue")
	if code != 0 || !strings.Contains(text, "Linked projects 40") || !strings.Contains(text, "No date") || strings.Contains(text, "last_at") || strings.Contains(text, "12:30") {
		t.Fatal("invalid status table")
	}
}

func TestClassListProjection(t *testing.T) {
	f := &classFixture{status: 200, body: `{"success":true,"data":{"teacher":true,"members":"hidden-value","classes":[{"uid":"art","name":"Studio Art","role":"lead","students":"hidden-value"},{"uid":"code","name":"name@example.invalid","role":"teacher"},{"uid":"math","name":"\u001b[2J\u202e","role":"lead"}]}}`}
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		out, code := runClassFixture(t, f, nil, args...)
		if f.url != defaultAPIURL+"/private/classes" || code != 0 || !strings.Contains(out, "Studio Art") || strings.Count(out, "[name hidden]") != 2 || strings.Contains(out, "[2J") {
			t.Fatal("unexpected class list")
		}
	}
}

func TestClassEmptyViews(t *testing.T) {
	for _, row := range []struct {
		data, expected string
		args           []string
	}{
		{`{"teacher":true,"classes":[]}`, "No active classes", []string{"list"}},
		{`{"projects":[],"milestones":[]}`, "No milestones", []string{"status", "art"}},
		{`{"projects":[],"milestones":[]}`, `"milestones": []`, []string{"status", "art", "--json"}},
	} {
		f := &classFixture{status: 200, body: `{"success":true,"data":` + row.data + `}`}
		out, code := runClassFixture(t, f, nil, row.args...)
		if code != 0 || !strings.Contains(out, row.expected) {
			t.Fatal("unexpected empty result")
		}
	}
}

func TestClassCredentialAndArgumentBoundaries(t *testing.T) {
	f := &classFixture{status: 200, body: "never requested"}
	for _, k := range []string{"BLAZIUM_ACCESS_TOKEN", "BLAZIUM_SECRET_KEY", "BLAZIUM_BEARER_TOKEN", "BLAZIUM_GAME_UID", "BLAZIUM_API_URL", "BLAZIUM_UPLOAD_URL", "BLAZIUM_USER_TOKEN"} {
		value := "hidden-value"
		if k == "BLAZIUM_USER_TOKEN" {
			value = ""
		}
		_, code := runClassFixture(t, f, map[string]string{k: value}, "list", "--json")
		if code != exitUsage || f.calls != 0 {
			t.Fatal("unsafe credentials", k)
		}
	}
	for _, value := range []string{"upl_hidden-value", "invalid\r\nheader"} {
		_, code := runClassFixture(t, f, map[string]string{"BLAZIUM_USER_TOKEN": value}, "list")
		if code != exitUsage || f.calls != 0 {
			t.Fatal("accepted an invalid token")
		}
	}
	for _, args := range [][]string{
		{"status"}, {"list", "hidden-value"}, {"status", "a/hidden-value"}, {"status", "art?class=hidden-value"}, {"status", strings.Repeat("a", 65)}, {"status", "a", "b"},
		{"list", "--access=hidden-value"}, {"list", "--secret=hidden-value"}, {"list", "--secret-stdin"}, {"list", "--game=hidden-value"}, {"status", "a", "--url=https://example.invalid"}, {"list", "--upload=https://example.invalid"}, {"list", "--user-token=hidden-value"},
	} {
		_, code := runClassFixture(t, f, nil, args...)
		if code != exitUsage || f.calls != 0 {
			t.Fatal("accepted invalid flags or identifiers")
		}
	}
}

func TestClassSafeErrorsAndNoRedirect(t *testing.T) {
	for _, status := range []int{0, 302, 401, 403, 404, 405, 429, 500} {
		f := &classFixture{status: status, body: `{"error":{"code":4039,"message":"hidden-value"}}`}
		out, code := runClassFixture(t, f, nil, "list", "--json")
		var data struct {
			OK   bool
			Exit int `json:"exit_code"`
		}
		want := exitAPI
		if status == 0 {
			want = exitNetwork
		}
		if f.calls != 1 || code != want || json.Unmarshal([]byte(out), &data) != nil || data.OK || data.Exit != want || strings.Contains(out, "deploy key") {
			t.Fatal("wrong error or redirect", status)
		}
		if status == 404 && !strings.Contains(out, "unavailable on this server") {
			t.Fatal("old server needs guidance")
		}
	}
}

func TestClassRejectsIncompleteData(t *testing.T) {
	for _, body := range []string{`{"success":false}`, `{"success":true,"data":{"teacher":false,"classes":[]}}`, `{"success":true,"data":{"teacher":true}}`, "<html>", strings.Repeat(" ", maxResponseBytes+1)} {
		f := &classFixture{status: 200, body: body}
		if _, code := runClassFixture(t, f, nil, "list"); code != exitAPI {
			t.Fatal("missing list was accepted")
		}
	}
	for _, rows := range []string{
		`[{"uid":"art","name":"Art","role":"assistant"}]`,
		`[{"uid":"art","name":"Art","role":"lead"},{"uid":"art","name":"Art","role":"teacher"}]`,
		`[{"uid":"a/b","name":"Art","role":"lead"}]`,
	} {
		f := &classFixture{status: 200, body: `{"success":true,"data":{"teacher":true,"classes":` + rows + `}}`}
		if _, code := runClassFixture(t, f, nil, "list"); code != exitAPI {
			t.Fatal("bad list was accepted")
		}
	}
	raw := classFixtureBoard()
	for _, pair := range [][2]string{
		{`"uid":"7"`, `"uid":"6"`}, {`"uid":"7"`, `"uid":"07"`}, {"2026-05-18", "2026-02-31"}, {`"due_date":""`, `"due_date":null`},
		{`"milestone":"6"`, `"milestone":"7"`}, {`"milestone":"6"`, `"milestone":"12"`},
		{`"uid":"hidden-value-2"`, `"uid":"hidden-value-1"`}, {"hidden-value-1-1", "hidden-value-1-0"},
		{`"late":true`, `"late":null`}, {"2026-05-01T20:50:00Z", "bad-time"}, {`"submissions":`, `"withheld":`},
	} {
		body := strings.Replace(raw, pair[0], pair[1], 1)
		if body == raw {
			t.Fatal("invalid test scenario")
		}
		f := &classFixture{status: 200, body: body}
		if _, code := runClassFixture(t, f, nil, "status", "art"); code != exitAPI {
			t.Fatal("accepted inconsistent board")
		}
	}
}

func TestClassCommandDispatch(t *testing.T) {
	f := &classFixture{status: 200, body: "no request expected"}
	for _, args := range [][]string{nil, {"--help"}} {
		out, code := runClassFixture(t, f, nil, args...)
		if code != exitOK || !strings.Contains(out, "chauffeur class [command]") ||
			!strings.Contains(out, "list") || !strings.Contains(out, "status") || !strings.Contains(out, "submit") {
			t.Fatal("missing class help")
		}
	}
	for _, args := range [][]string{
		{"--json"}, {"submit"}, {"submit", "--json"}, {"submit", "hidden-value"},
		{"hidden-value"}, {"hidden-value", "--json"}, {"status", "--json"},
	} {
		out, code := runClassFixture(t, f, nil, args...)
		if code != exitUsage {
			t.Fatal("incomplete or unknown class operation returned success")
		}
		if args[0] == "submit" && !strings.Contains(out, "Nothing was submitted") {
			t.Fatal("missing hand-in guidance")
		}
		if wantsJSON(args) {
			var reply struct {
				OK    *bool
				Exit  int `json:"exit_code"`
				Error string
			}
			if json.Unmarshal([]byte(out), &reply) != nil || reply.OK == nil || *reply.OK || reply.Exit != exitUsage || reply.Error == "" {
				t.Fatal("expected one structured usage error")
			}
		}
	}
	if f.calls != 0 {
		t.Fatal("help and invalid operations must not query the service")
	}
}
