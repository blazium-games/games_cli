package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassSubmit(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/tool/submit" || r.Method != "POST" || r.Header.Get("X-Access-Token") != "upl_staffstudent" || r.Header.Get("X-Secret-Key") != "fixture" {
			t.Error("wrong endpoint or auth")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["build_id"] != "v1" || body["note"] != "First draft" {
			t.Error("wrong submission", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"handin":"h1","build_id":"v1","late":false,"submitted_at":"2027-01-01T10:00:00Z","note":"private"}}`))
	}))
	defer server.Close()
	body := map[string]any{"build_id": "v1", "note": "First draft"}
	if _, err := submitHandin(NewClient(server.URL, "project", "fixture"), body); err == nil {
		t.Fatal("deploy key accepted")
	}
	if _, err := submitHandin(NewBearerClient(server.URL, "fixture", "game"), body); err == nil {
		t.Fatal("bearer accepted")
	}
	out, err := submitHandin(NewClient(server.URL, "upl_staffstudent", "fixture"), body)
	if err != nil || out["handin"] != "h1" || out["late"] != false || calls != 1 || out["note"] != nil {
		t.Fatal("receipt", err, out)
	}
}
func TestSubmissionNoteBounds(t *testing.T) {
	file := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(file, []byte(strings.Repeat("é", 500)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := handinText(file, 500); err != nil {
		t.Fatal(err)
	}
	if _, err := handinText(file, 499); err == nil {
		t.Fatal("oversized note accepted")
	}
}
