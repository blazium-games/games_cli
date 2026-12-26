package main

import (
	"bytes"
	"github.com/spf13/pflag"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCrashUsageAndTriage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("X-Access-Token") != "tok" || r.Header.Get("X-Secret-Key") != testSecret {
			t.Error("expected authenticated read")
		}
		switch r.RequestURI {
		case "/api/v1/tool/crash-usage":
			okJSON(w, map[string]any{"limits": []any{map[string]any{"what": "files", "sender": "game", "used": 3, "limit": 3, "left": 0, "room_at": "tomorrow"}}, "stored": 7, "refused": 0, "reasons": []any{map[string]any{"count": 1, "reason": "file_limit", "message": "Files full", "fix": "Try later"}}})
		case "/api/v1/tool/crash-groups?page=2&sort=count&status=regressed":
			okJSON(w, map[string]any{"groups": []any{map[string]any{"status": "regressed", "sample_crash_id": "r1", "count": 3}}, "next_page": 3})
		default:
			t.Errorf("unexpected route %s", r.RequestURI)
		}
	}))
	defer srv.Close()
	deployCmd(t, map[string]string{"BLAZIUM_ACCESS_TOKEN": "tok", "BLAZIUM_SECRET_KEY": testSecret, "BLAZIUM_API_URL": srv.URL + "/api/v1", "BLAZIUM_UPLOAD_URL": srv.URL + "/api/v1"})
	var buffer bytes.Buffer
	oldJSON, oldOut := jsonOutput, stdout
	jsonOutput, stdout = false, &buffer
	t.Cleanup(func() {
		jsonOutput, stdout = oldJSON, oldOut
		crashGroupsCmd.Flags().VisitAll(func(f *pflag.Flag) { _ = f.Value.Set(f.DefValue); f.Changed = false })
	})
	if err := crashUsageCmd.RunE(crashUsageCmd, nil); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"7 reports stored, 0 refused", "3 of 3 used, 0 left", "room at tomorrow", "Try later"} {
		if !strings.Contains(buffer.String(), s) {
			t.Fatalf("missing %q in %q", s, buffer.String())
		}
	}
	path, err := crashGroupPath(crashGroupsCmd)
	if err != nil || path != "/tool/crash-groups" {
		t.Fatal(path, err)
	}
	for k, v := range map[string]string{"sort": "count", "page": "2", "status": "regressed"} {
		if err := crashGroupsCmd.Flags().Set(k, v); err != nil {
			t.Fatal(err)
		}
	}
	buffer.Reset()
	jsonOutput = true
	if err := crashGroupsCmd.RunE(crashGroupsCmd, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buffer.String(), `"next_page": 3`) || !strings.Contains(buffer.String(), "r1") {
		t.Fatal(buffer.String())
	}
	_ = crashGroupsCmd.Flags().Set("page", "0")
	if _, err := crashGroupPath(crashGroupsCmd); err == nil {
		t.Fatal("accepted page 0")
	}
}
