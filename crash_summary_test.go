package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCrashSummaryOutput(t *testing.T) {
	report := map[string]any{"id": "one", "app_id": "game", "group_id": "a+b", "build_id": "private/path", "message": "private", "metadata": map[string]any{"user": "private"}, "missing_modules": []any{"private", "private"}, "has_dump": true, "has_log": false, "has_stack": "private", "future": "private"}
	var refuse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.RequestURI != "/api/v1/tool/crashes/one" || r.Header.Get("X-Secret-Key") != testSecret {
			t.Error("unexpected request")
		}
		if refuse.Load() {
			http.Error(w, "private detail", http.StatusForbidden)
			return
		}
		okJSON(w, report)
	}))
	defer srv.Close()
	deployCmd(t, map[string]string{"BLAZIUM_ACCESS_TOKEN": "tok", "BLAZIUM_SECRET_KEY": testSecret, "BLAZIUM_API_URL": srv.URL + "/api/v1", "BLAZIUM_UPLOAD_URL": srv.URL + "/api/v1"})
	var buf bytes.Buffer
	oldJSON, oldOut := jsonOutput, stdout
	stdout = &buf
	flags := crashGetCmd.Flags()
	flag := flags.Lookup("summary-only")
	old, changed := flag.Value.String(), flag.Changed
	defer func() { jsonOutput, stdout = oldJSON, oldOut; _ = flag.Value.Set(old); flag.Changed = changed }()
	run := func() error { buf.Reset(); return crashGetCmd.RunE(crashGetCmd, []string{"one"}) }
	if err := run(); err != nil || !strings.Contains(buf.String(), "private") {
		t.Fatal("full output changed", err)
	}
	if err := flags.Set("summary-only", "true"); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []bool{false, true} {
		jsonOutput = mode
		if err := run(); err != nil {
			t.Fatal(err)
		}
		s := strings.ReplaceAll(buf.String(), " ", "")
		if strings.Contains(s, "private") {
			t.Fatal("unfiltered output")
		}
		for _, want := range []string{`"summary_only":true`, `"group_id":"a+b"`, `"has_dump":true`, `"has_log":false`, `"missing_module_count":2`} {
			if !strings.Contains(s, want) {
				t.Fatalf("missing %q in %s", want, s)
			}
		}
	}
	report["id"] = "wrong"
	if err := run(); err == nil || buf.Len() != 0 {
		t.Fatal("expected mismatched response to fail closed")
	}
	refuse.Store(true)
	if err := run(); err == nil || strings.Contains(err.Error(), "private") || buf.Len() != 0 {
		t.Fatal("service error was exposed")
	}
}
