package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestAnalyticsExportWaitAndDownload(t *testing.T) {
	origGap := analyticsExportPollGap
	analyticsExportPollGap = 5 * time.Millisecond
	// The limit of other downloads does not apply to an export.
	origMax := maxDownloadBytes
	maxDownloadBytes = 8
	t.Cleanup(func() { analyticsExportPollGap, maxDownloadBytes = origGap, origMax })

	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write([]byte(`{"event":"level_complete","install_hash":"ih_abc"}` + "\n"))
	_ = gz.Close()

	polls := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/private/games/game-776/analytics/exports"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["format"] != "jsonl.gz" || body["from"] != "2026-12-01" || body["to"] != "2026-12-20" {
				t.Errorf("unexpected POST body: %+v", body)
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"uid":    "exp_cli_1",
					"status": "queued",
					"format": "jsonl.gz",
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/private/games/game-776/analytics/exports/exp_cli_1"):
			polls++
			status := "running"
			dl := ""
			if polls >= 2 {
				status = "done"
				dl = srv.URL + "/download/exp_cli_1.jsonl.gz"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"uid":          "exp_cli_1",
					"status":       status,
					"format":       "jsonl.gz",
					"row_count":    1,
					"byte_size":    gzBuf.Len(),
					"download_url": dl,
					"history_warning": map[string]any{
						"expiring_soon": true,
						"message":       "10 events will pass your Free plan window soon.",
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/download/exp_cli_1.jsonl.gz":
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(gzBuf.Bytes())
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/private/games/game-776/analytics/exports"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"exports": []map[string]any{
						{"uid": "exp_cli_1", "status": "done", "format": "jsonl.gz", "row_count": 1, "byte_size": gzBuf.Len()},
					},
				},
			})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("BLAZIUM_BEARER_TOKEN", "dev-token-776")
	viper.Set("game_uid", "game-776")
	viper.Set("url", srv.URL)
	t.Cleanup(func() {
		viper.Set("game_uid", "")
		viper.Set("url", "")
	})

	outFile := filepath.Join(t.TempDir(), "events.jsonl.gz")
	cmd := newAnalyticsExportCmd()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetArgs([]string{"--from", "2026-12-01", "--to", "2026-12-20", "--format", "jsonl.gz", "--out", outFile})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("export command failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "exp_cli_1") || !strings.Contains(stdout.String(), "Warning:") {
		t.Fatalf("unexpected stdout: %s", stdout.String())
	}
	gotBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("expected downloaded file at %s: %v", outFile, err)
	}
	if !bytes.Equal(gotBytes, gzBuf.Bytes()) {
		t.Fatalf("downloaded bytes did not match archive")
	}

	// Verify --list mode works cleanly too.
	listCmd := newAnalyticsExportCmd()
	var listOut bytes.Buffer
	listCmd.SetOut(&listOut)
	listCmd.SetArgs([]string{"--list"})
	if err := listCmd.Execute(); err != nil {
		t.Fatalf("--list failed: %v", err)
	}
	if !strings.Contains(listOut.String(), "exp_cli_1") {
		t.Fatalf("unexpected --list stdout: %s", listOut.String())
	}

	// Reject bad format before touching the network.
	badCmd := newAnalyticsExportCmd()
	badCmd.SetArgs([]string{"--format", "xml"})
	if err := badCmd.Execute(); err == nil {
		t.Fatal("expected error for invalid format")
	}
}
