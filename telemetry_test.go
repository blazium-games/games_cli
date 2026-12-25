package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// telemetryService gives one answer to every request, and keeps what was asked.
func telemetryService(t *testing.T, answer map[string]any) (map[string]string, *url.URL) {
	t.Helper()
	asked := &url.URL{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked = *r.URL
		if strings.HasPrefix(r.URL.Path, "/api/v1/tool/") && (r.Header.Get("X-Secret-Key") != testSecret || r.Header.Get("X-Access-Token") != "tok") {
			t.Errorf("%s: missing the deploy key", r.URL.Path)
		}
		if answer == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		okJSON(w, answer)
	}))
	t.Cleanup(srv.Close)
	return map[string]string{"BLAZIUM_API_URL": srv.URL + "/api/v1", "BLAZIUM_ACCESS_TOKEN": "tok", "BLAZIUM_SECRET_KEY": testSecret, "BLAZIUM_BEARER_TOKEN": "", "BLAZIUM_GAME_UID": ""}, asked
}

func wantAll(t *testing.T, out string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(out, part) {
			t.Errorf("%q is missing in:\n%s", part, out)
		}
	}
}

func side(build string, value float64, devices int, enough bool) map[string]any {
	return map[string]any{"build_id": build, "group": build, "value": value, "windows": 900, "devices": devices, "devices_estimated": devices > 41, "enough_data": enough}
}

func TestMetricsQuerySendsTheQuestion(t *testing.T) {
	env, asked := telemetryService(t, map[string]any{
		"metric": "frame_time", "unit": "ms", "statistic": "p95", "from": "2026-12-01T00:00:00Z", "to": "2026-12-20T00:00:00Z",
		"groups": []any{side("res://a\x1b[2J.tscn", 41.268, 120, true), side("res://b.tscn", 90, 3, false)}, "groups_total": 25,
	})
	out, err := runCLI(t, env, "metrics", "query", "frame_time", "--by", "scene", "--statistic", "p95", "--from", "2026-12-01", "--filter", "os=windows", "--filter", "attributes.mode=co=op")
	if err != nil {
		t.Fatal(err)
	}
	q := asked.Query()
	if asked.Path != "/api/v1/tool/metrics/query" || q.Get("metric") != "frame_time" || q.Get("group_by") != "scene" || q.Get("from") != "2026-12-01" || q.Get("os") != "windows" || q.Get("attributes.mode") != "co=op" || q.Has("step") {
		t.Errorf("asked %s", asked)
	}
	wantAll(t, out, "p95 of frame_time in ms, 2026-12-01 to 2026-12-20 (UTC)", "41.27", "about 120 devices, 900 windows", "3 devices, 900 windows, not enough data", "23 more groups")
	if strings.Contains(out, "\x1b") {
		t.Error("a scene name reached the terminal with a control code")
	}
}

func TestMetricsRefuseAWrongQuestion(t *testing.T) {
	env, asked := telemetryService(t, map[string]any{})
	for _, args := range [][]string{
		{"metrics", "query", "frame_time", "--filter", "windows"},
		{"metrics", "query", "frame_time", "--filter", "os=windows", "--filter", "os=linux"},
		{"metrics", "query", "frame_time", "--filter", "metric=memory"},
		{"metrics", "query"},
		{"metrics", "compare", "frame_time", "--build-a", "one"},
		{"errors", "--limit", "500"},
		{"errors", "--since", "yesterday"},
	} {
		if _, err := runCLI(t, env, args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if asked.Path != "" {
		t.Errorf("a wrong question was sent: %s", asked)
	}
}

func TestMetricsCompare(t *testing.T) {
	answer := map[string]any{
		"metric": "frame_time", "unit": "ms", "statistic": "p95", "from": "2026-12-01T00:00:00Z", "to": "2026-12-20T00:00:00Z",
		"a": side("one", 20, 40, true), "b": side("two", 30, 41, true), "verdict": "higher", "change": 10, "change_percent": 50,
	}
	env, asked := telemetryService(t, answer)
	args := []string{"metrics", "compare", "frame_time", "--build-a", "one", "--build-b", "two"}
	out, err := runCLI(t, env, args...)
	if err != nil {
		t.Fatal(err)
	}
	if q := asked.Query(); q.Get("build_a") != "one" || q.Get("build_b") != "two" {
		t.Errorf("asked %s", asked)
	}
	wantAll(t, out, "B is higher (+50.0%)", "40 devices")
	if out, err = runCLI(t, env, append(args, "--json")...); err != nil {
		t.Fatal(err)
	}
	wantAll(t, out, `"verdict": "higher"`)

	answer["verdict"], answer["change_percent"] = "not_enough_data", nil
	if out, err = runCLI(t, env, args...); err != nil {
		t.Fatal(err)
	}
	wantAll(t, out, "Not enough data to compare")
	if strings.Contains(out, "%") {
		t.Errorf("a change without enough data:\n%s", out)
	}
}

func TestMetricsListAndWorst(t *testing.T) {
	env, _ := telemetryService(t, map[string]any{"metrics": []any{map[string]any{"name": "memory", "type": "gauge", "unit": "bytes", "windows_7_days": 12, "last_seen": "2026-12-20T10:00:00Z"}}})
	out, err := runCLI(t, env, "metrics")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, out, "memory", "gauge", "12")

	env, asked := telemetryService(t, map[string]any{
		"metric": "fps", "unit": "", "statistic": "min", "based_on": side("", 0, 30, true),
		"windows": []any{map[string]any{"start": "2026-12-20T10:00:00Z", "min": 4, "scene": "res://boss.tscn", "build_id": "two", "os": "linux", "gpu_family": "intel", "crashes": []any{map[string]any{"id": "crash-7"}}}},
	})
	if out, err = runCLI(t, env, "metrics", "worst", "fps", "--statistic", "min", "--order", "lowest"); err != nil {
		t.Fatal(err)
	}
	if asked.Path != "/api/v1/tool/metrics/worst" || asked.Query().Get("order") != "lowest" {
		t.Errorf("asked %s", asked)
	}
	wantAll(t, out, "min of fps in units", "res://boss.tscn", "crash-7", "30 devices")
}

func TestErrorsCommand(t *testing.T) {
	env, asked := telemetryService(t, map[string]any{"errors": []any{map[string]any{
		"count": 12, "runs": 5, "last_seen": "2026-12-20T10:00:00Z", "version": "1.3.0", "file": "res://player.gd", "line": 42, "message": "Invalid call\nrun this",
	}}, "next_page": 2})
	out, err := runCLI(t, env, "errors", "--since", "7d", "--build-id", "two", "--sort", "count")
	if err != nil {
		t.Fatal(err)
	}
	if q := asked.Query(); asked.Path != "/api/v1/tool/errors" || q.Get("build_id") != "two" || q.Get("sort") != "count" || q.Get("since") == "" || q.Get("page") != "1" {
		t.Errorf("asked %s", asked)
	}
	wantAll(t, out, "res://player.gd:42", "Invalid call", "More: --page 2")
	if strings.Contains(out, "\nrun this") {
		t.Error("a message went over two lines")
	}
}

func TestHealthNeedsADeveloperLogin(t *testing.T) {
	env, asked := telemetryService(t, map[string]any{"builds": []any{
		map[string]any{"version": "1.3.0", "os": "windows", "arch": "x86_64", "channel": "stable", "band": "healthy", "devices": 50, "boot_ok": 49, "crash_free_rate": 0.98, "build_id": "two"},
		map[string]any{"version": "1.2.0", "os": "web", "arch": "wasm32", "channel": "stable", "band": "unrated", "build_id": "one"},
	}})
	if _, err := runCLI(t, env, "health", "--game", "g1"); err == nil || !strings.Contains(err.Error(), "BLAZIUM_BEARER_TOKEN") {
		t.Errorf("a deploy key was accepted: %v", err)
	}
	env["BLAZIUM_BEARER_TOKEN"] = "login"
	if _, err := runCLI(t, env, "health"); err == nil {
		t.Error("no game was accepted")
	}
	env["BLAZIUM_GAME_UID"] = "g1"
	out, err := runCLI(t, env, "health")
	if err != nil {
		t.Fatal(err)
	}
	if asked.Path != "/api/v1/private/games/g1/health" {
		t.Errorf("asked %s", asked)
	}
	wantAll(t, out, "1.3.0", "98.0%", "unrated")
}

func TestTelemetryOnAnOlderService(t *testing.T) {
	env, _ := telemetryService(t, nil)
	if _, err := runCLI(t, env, "metrics"); err == nil || !strings.Contains(err.Error(), "does not have these routes yet") {
		t.Errorf("got %v", err)
	}
}
