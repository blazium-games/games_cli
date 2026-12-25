package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// analyticsServer answers with reply and keeps what it was asked.
func analyticsServer(t *testing.T, reply func(w http.ResponseWriter, n int, body map[string]any)) (map[string]string, *[]map[string]any) {
	t.Helper()
	asked := &[]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/private/analytics/query" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer dev-login" {
			t.Errorf("%s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		*asked = append(*asked, body)
		w.Header().Set("Content-Type", "application/json")
		reply(w, len(*asked), body)
	}))
	t.Cleanup(srv.Close)
	return map[string]string{"BLAZIUM_BEARER_TOKEN": "dev-login", "BLAZIUM_GAME_UID": "g1", "BLAZIUM_API_URL": srv.URL + "/api/v1"}, asked
}

const oneAnswer = `{"success":true,"data":{"step":"total","group_by":["country"],
 "metrics":[{"name":"new_players","unit":"players"},{"name":"retention_day_1","unit":"ratio"},{"name":"earnings","unit":"cents","currency":"USD"}],
 "games":[{"game_uid":"g1","name":"Game","from":"2026-11-09T00:00:00Z","to":"2026-12-01T00:00:00Z","limited_by_plan":true,"first_allowed_day":"2026-11-09","more_history_on":"Grow",
 "compare_to":{"from":"2026-10-01T00:00:00Z","to":"2026-11-01T00:00:00Z","limited_by_plan":true,"reason":"The plan does not show that period"},"total_groups":3,"next_offset":2,
 "groups":[{"group":{"country":"DE"},"values":{"new_players":{"value":1234,"complete":true},"retention_day_1":{"value":0.256,"complete":false},"earnings":{"value":1037,"complete":true}}},
 {"group":{"country":"\u001b[31mX"},"values":{"new_players":{"value":0,"complete":true},"retention_day_1":{"value":null,"complete":true},"earnings":{"value":0,"complete":true}}}]}]}}`

func TestAnalyticsQueryAsksAndPrints(t *testing.T) {
	env, asked := analyticsServer(t, func(w http.ResponseWriter, _ int, _ map[string]any) { fmt.Fprint(w, oneAnswer) })
	out, err := runCLI(t, env, "analytics", "query", "--metrics", "new_players,events:level_end", "--from", "2026-11-01", "--to", "2026-12-01", "--step", "total",
		"--by", "country", "--filter", "country!=FR", "--filter", "field.score>10.5", "--filter", "referrer~a=b", "--compare-to", "2026-10-01..2026-11-01", "--sort", "-new_players", "--limit", "2")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(`{"games":["g1"],"metrics":["new_players",{"metric":"events","event":"level_end","as":"events_level_end"}],"from":"2026-11-01","to":"2026-12-01","step":"total",
		"group_by":["country"],"filters":{"and":[{"field":"country","is_not":"FR"},{"field":"field.score","greater_than":10.5},{"field":"referrer","contains":"a=b"}]},
		"compare_to":{"from":"2026-10-01","to":"2026-11-01"},"sort":"-new_players","limit":2}`), &want)
	if !reflect.DeepEqual((*asked)[0], want) {
		t.Errorf("asked %v\nwant  %v", (*asked)[0], want)
	}
	for _, part := range []string{"Your plan shows days from 2026-11-09. Grow shows the whole period", "Not compared: The plan does not show that period", "earnings (USD)", "2 of 3 groups. Add --offset 2"} {
		if !strings.Contains(out, part) {
			t.Errorf("no %q in\n%s", part, out)
		}
	}
	lines := strings.Split(out, "\n")
	row := func(name string) []string {
		for _, l := range lines {
			if strings.HasPrefix(l, name) {
				return strings.Fields(l)
			}
		}
		t.Fatalf("no row %s in\n%s", name, out)
		return nil
	}
	if got := row("DE"); !reflect.DeepEqual(got, []string{"DE", "1234", "25.6%*", "10.37"}) {
		t.Error(got)
	}
	if strings.Contains(out, "\x1b") {
		t.Error("a value that a game sent reached the terminal as it is")
	}
	if !strings.Contains(out, " 0  ") || !strings.Contains(out, " - ") {
		t.Errorf("0 and no value look the same:\n%s", out)
	}
}

func TestAnalyticsQueryReadsAFile(t *testing.T) {
	env, asked := analyticsServer(t, func(w http.ResponseWriter, _ int, _ map[string]any) { fmt.Fprint(w, oneAnswer) })
	delete(env, "BLAZIUM_GAME_UID")
	file := tempFile(t, "q.json", `{"games":["a","b"],"metrics":["sessions"],"step":"day"}`)
	out, err := runCLI(t, env, "analytics", "query", "--in", file, "--step", "week", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var printed map[string]any
	if err := json.Unmarshal([]byte(out), &printed); err != nil || printed["games"] == nil {
		t.Errorf("%v: %s", err, out)
	}
	if got := (*asked)[0]; !reflect.DeepEqual(got, map[string]any{"games": []any{"a", "b"}, "metrics": []any{"sessions"}, "step": "week"}) {
		t.Error(got)
	}
}

func TestAnalyticsQueryExplainsMistakes(t *testing.T) {
	env, asked := analyticsServer(t, func(w http.ResponseWriter, n int, _ map[string]any) {
		w.WriteHeader(http.StatusBadRequest)
		if n == 1 {
			fmt.Fprint(w, `{"success":false,"error":{"code":4002,"message":"The metric \"new_player\" is not known. Did you mean \"new_players\"?"},"data":{"allowed":["new_players"],"closest":"new_players"}}`)
			return
		}
		fmt.Fprint(w, `{"success":false,"error":{"code":4002,"message":"step x is not known"},"data":{"allowed":["day","total"]}}`)
	})
	if _, err := runCLI(t, env, "analytics", "query", "--metrics", "new_player"); err == nil || strings.Count(err.Error(), "Did you mean") != 1 {
		t.Error(err)
	}
	if _, err := runCLI(t, env, "analytics", "query", "--metrics", "sessions", "--step", "x"); err == nil || !strings.Contains(err.Error(), "It can be day, total") {
		t.Error(err)
	}
	sent := len(*asked)
	for _, args := range [][]string{{}, {"--metrics", "a", "--filter", "country"}, {"--metrics", "a", "--filter", "x>many"}, {"--in", tempFile(t, "bad.json", "[]")}} {
		if _, err := runCLI(t, env, append([]string{"analytics", "query"}, args...)...); exitCode(err) != exitUsage || err == nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	// A deploy key is never tried.
	if _, err := runCLI(t, map[string]string{"BLAZIUM_ACCESS_TOKEN": "a", "BLAZIUM_SECRET_KEY": "s", "BLAZIUM_API_URL": env["BLAZIUM_API_URL"], "BLAZIUM_GAME_UID": "g1"}, "analytics", "query", "--metrics", "a"); err == nil || !strings.Contains(err.Error(), "mcp:analytics.read") {
		t.Error(err)
	}
	if len(*asked) != sent {
		t.Error("a question that cannot work was sent")
	}
}

func TestAnalyticsExportReadsEveryPage(t *testing.T) {
	old := exportPageWait
	exportPageWait = time.Millisecond
	defer func() { exportPageWait = old }()
	env, asked := analyticsServer(t, func(w http.ResponseWriter, _ int, body map[string]any) {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		offset, _ := body["offset"].(float64)
		if offset == 0 {
			w.Header().Set("X-Next-Offset", "200")
			fmt.Fprint(w, "game,country,events\n\"A\nB\",DE,1\n")
			return
		}
		fmt.Fprint(w, "game,country,events\n\"A\nB\",FR,2\n")
	})
	file := filepath.Join(t.TempDir(), "out.csv")
	out, err := runCLI(t, env, "analytics", "export", "--metrics", "events", "--by", "country", "--out", file)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(file)
	if string(raw) != "game,country,events\n\"A\nB\",DE,1\n\"A\nB\",FR,2\n" {
		t.Errorf("%q", raw)
	}
	if !strings.Contains(out, "Saved 2 lines") || len(*asked) != 2 || (*asked)[0]["limit"] != 200.0 {
		t.Errorf("%s %v", out, *asked)
	}
	// With a limit it is one page, and the rest is named.
	out, err = runCLI(t, env, "analytics", "export", "--metrics", "events", "--limit", "5", "--out", file)
	if err != nil || !strings.Contains(out, "--offset 200") || len(*asked) != 3 {
		t.Errorf("%v %s", err, out)
	}
	if _, err := runCLI(t, env, "analytics", "export", "--metrics", "events"); exitCode(err) != exitUsage {
		t.Error(err)
	}
}

// The page gets smaller when the service finds it too large, and a retry leaves
// no note in the file.
func TestAnalyticsExportToStdout(t *testing.T) {
	old := exportPageWait
	exportPageWait = time.Millisecond
	defer func() { exportPageWait = old }()
	env, asked := analyticsServer(t, func(w http.ResponseWriter, n int, body map[string]any) {
		switch {
		case n == 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"success":false,"error":{"code":5001,"message":"later"}}`)
		case body["limit"].(float64) > 100:
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"success":false,"error":{"code":4002,"message":"The answer has too many rows. Add a filter"}}`)
		default:
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			if body["offset"] == nil {
				w.Header().Set("X-Next-Offset", "100")
			}
			fmt.Fprint(w, "game,\"two\nlines\"\nA,1\n")
		}
	})
	out, err := runCLI(t, env, "analytics", "export", "--metrics", "events", "--out", "-")
	if err != nil || !strings.HasPrefix(out, "game,\"two\nlines\"\nA,1\nA,1\n") {
		t.Errorf("%v %q", err, out)
	}
	if len(*asked) != 4 || (*asked)[3]["offset"] != 100.0 {
		t.Error(*asked)
	}
}

func TestAnalyticsQuestionPrecedence(t *testing.T) {
	env, asked := analyticsServer(t, func(w http.ResponseWriter, _ int, _ map[string]any) { fmt.Fprint(w, oneAnswer) })
	file := tempFile(t, "q.json", `{"games":["a","b"],"metrics":["sessions"],"offset":200}`)
	event := strings.Repeat("\u00e9", 40)
	for _, args := range [][]string{{"--in", file}, {"--in", file, "--game", "c", "--offset", "0"}, {"--metrics", "events:" + event + "1,events:" + event + "2"}} {
		if _, err := runCLI(t, env, append([]string{"analytics", "query"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	if got := (*asked)[0]; !reflect.DeepEqual(got["games"], []any{"a", "b"}) || got["offset"] != 200.0 {
		t.Errorf("the file's games were replaced: %v", got)
	}
	if got := (*asked)[1]; !reflect.DeepEqual(got["games"], []any{"c"}) || got["offset"] != 0.0 {
		t.Error(got)
	}
	names := map[string]bool{}
	for _, m := range (*asked)[2]["metrics"].([]any) {
		name := m.(map[string]any)["as"].(string)
		if len(name) > 64 || !utf8.ValidString(name) {
			t.Errorf("%d bytes: %q", len(name), name)
		}
		names[name] = true
	}
	if len(names) != 2 {
		t.Error(names)
	}
}

// A refusal must not empty a file that is already there.
func TestAnalyticsExportKeepsTheFileAfterARefusal(t *testing.T) {
	env, _ := analyticsServer(t, func(w http.ResponseWriter, n int, _ map[string]any) {
		if n == 1 {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"success":false,"error":{"code":4030,"message":"You cannot read the analytics of g1"}}`)
			return
		}
		fmt.Fprint(w, oneAnswer) // a service that does not know CSV yet
	})
	file := tempFile(t, "out.csv", "old")
	for _, want := range []string{"mcp:analytics.read", "not with a CSV"} {
		if _, err := runCLI(t, env, "analytics", "export", "--metrics", "events", "--out", file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %s", err, want)
		}
	}
	if raw, _ := os.ReadFile(file); string(raw) != "old" {
		t.Errorf("%q", raw)
	}
}
