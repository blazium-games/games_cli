package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestParseCLIFunnelStep(t *testing.T) {
	st, err := parseCLIFunnelStep("level_complete:world=2,score>=150,mode!=practice,tag~=boss,hero?")
	if err != nil {
		t.Fatal(err)
	}
	if st.Event != "level_complete" || len(st.Filters) != 5 {
		t.Fatalf("unexpected step: %+v", st)
	}
	want := []cliFunnelFilter{
		{Field: "world", Op: "eq", Value: "2"},
		{Field: "score", Op: "gte", Value: "150"},
		{Field: "mode", Op: "neq", Value: "practice"},
		{Field: "tag", Op: "contains", Value: "boss"},
		{Field: "hero", Op: "exists"},
	}
	for i := range want {
		if st.Filters[i] != want[i] {
			t.Fatalf("filter %d = %+v, want %+v", i, st.Filters[i], want[i])
		}
	}
	if _, err := parseCLIFunnelStep(":world=1"); err == nil {
		t.Fatal("missing event name should fail")
	}
	if _, err := parseCLIFunnelStep("ev:badfilter"); err == nil {
		t.Fatal("invalid filter expression should fail")
	}
}

func TestAnalyticsFunnelsCommands(t *testing.T) {
	var methods, paths []string
	var lastAccept string
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		paths = append(paths, r.URL.Path)
		lastAccept = r.Header.Get("Accept")
		lastBody = nil
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
		}
		if strings.Contains(lastAccept, "text/csv") {
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("step_index,event,count\n1,session_start,100\n2,boot_ok,80\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/analytics/funnels"):
			_, _ = w.Write([]byte(`{"success":true,"data":{"history":{"label":"45 days","since":"2026-11-09T00:00:00Z"},"builtins":[{"uid":"builtin:first_session","name":"First session","order_mode":"strict","count_unit":"players","steps":[{},{}]}],"funnels":[]}}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/analytics/funnels"):
			_, _ = w.Write([]byte(`{"success":true,"data":{"funnel":{"uid":"fnl_1","name":"Onboarding"}}}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/analytics/funnels/query"):
			_, _ = w.Write([]byte(`{"success":true,"data":{"funnel":{"name":"First session","order_mode":"strict","count_unit":"players","window_seconds":86400},"period":{"from":"2026-12-01","to":"2026-12-24","history_label":"45 days"},"steps":[{"step_index":0,"label":"Session start","count":100,"step_conversion":{"numerator":100,"denominator":100,"percent":100},"overall_conversion":{"numerator":100,"denominator":100,"percent":100},"drop_off":{"count":0,"percent":0},"median_seconds_from_prev":0},{"step_index":1,"label":"Boot OK","count":80,"step_conversion":{"numerator":80,"denominator":100,"percent":80},"overall_conversion":{"numerator":80,"denominator":100,"percent":80},"drop_off":{"count":20,"percent":20},"median_seconds_from_prev":12.5}],"biggest_drop":{"from_label":"Session start","to_label":"Boot OK","numerator":20,"denominator":100,"percent":20}}}`))
		case r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{"success":true,"data":{"deleted":true,"uid":"fnl_1"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	t.Setenv("BLAZIUM_BEARER_TOKEN", "test-token")
	prevURL, prevGame := viper.GetString("url"), viper.GetString("game_uid")
	viper.Set("url", srv.URL)
	viper.Set("game_uid", "g-1")
	t.Cleanup(func() {
		viper.Set("url", prevURL)
		viper.Set("game_uid", prevGame)
	})

	run := func(args ...string) string {
		t.Helper()
		cmd := newAnalyticsFunnelsCmd()
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("args %v failed: %v", args, err)
		}
		return buf.String()
	}

	out := run("list")
	if !strings.Contains(out, "builtin:first_session") {
		t.Fatalf("list output missing builtin funnel: %s", out)
	}

	out = run("create", "--name", "Onboarding", "--step", "session_start", "--step", "boot_ok:platform=windows", "--order", "strict", "--window", "3600", "--unit", "players")
	if !strings.Contains(out, "Created funnel Onboarding (fnl_1)") {
		t.Fatalf("create output: %s", out)
	}
	if lastBody["order_mode"] != "strict" || lastBody["count_unit"] != "players" {
		t.Fatalf("create body: %+v", lastBody)
	}

	out = run("query", "--funnel", "builtin:first_session", "--breakdown", "country", "--compare-builds", "1.0,1.1")
	if !strings.Contains(out, "80/100 (80.0%)") || !strings.Contains(out, "Biggest drop:") {
		t.Fatalf("query output: %s", out)
	}

	csvOut := run("query", "--funnel", "builtin:first_session", "--csv")
	if !strings.Contains(lastAccept, "text/csv") || !strings.Contains(csvOut, "step_index,event,count") {
		t.Fatalf("csv output: accept=%q out=%q", lastAccept, csvOut)
	}

	out = run("delete", "fnl_1")
	if !strings.Contains(out, "Deleted funnel fnl_1") {
		t.Fatalf("delete output: %s", out)
	}

	if len(paths) != 5 || methods[0] != "GET" || methods[1] != "POST" || methods[2] != "POST" || methods[3] != "POST" || methods[4] != "DELETE" {
		t.Fatalf("unexpected calls: methods=%v paths=%v", methods, paths)
	}
}
