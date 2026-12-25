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

func TestParseRemoteConfigSettingsBytes(t *testing.T) {
	jsonDoc := `{"settings":[{"key":"xp_mult","type":"number","default_value":2}]}`
	list, err := parseRemoteConfigSettingsBytes([]byte(jsonDoc))
	if err != nil || len(list) != 1 {
		t.Fatalf("json object parse failed: %v %v", list, err)
	}

	bareArray := `[{"key":"banner","type":"string","default_value":"hi"}]`
	list, err = parseRemoteConfigSettingsBytes([]byte(bareArray))
	if err != nil || len(list) != 1 {
		t.Fatalf("bare array parse failed: %v %v", list, err)
	}

	yamlDoc := "settings:\n  - key: hard_mode\n    type: bool\n    default_value: true\n"
	list, err = parseRemoteConfigSettingsBytes([]byte(yamlDoc))
	if err != nil || len(list) != 1 {
		t.Fatalf("yaml parse failed: %v %v", list, err)
	}

	if _, err := parseRemoteConfigSettingsBytes([]byte(`{"other":[]}`)); err == nil {
		t.Fatal("expected error when settings key is missing")
	}
	if _, err := parseRemoteConfigSettingsBytes([]byte(`   `)); err == nil {
		t.Fatal("expected error on empty file")
	}
}

func TestRemoteConfigCommandsHitExpectedRoutes(t *testing.T) {
	var seen []string
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		if r.Body != nil && r.ContentLength > 0 {
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/tool/remote-config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"dry_run":          lastBody["dry_run"],
					"setting_count":    1,
					"draft_revision":   2,
					"live_version_tag": "v1",
					"diff":             map[string]any{"added": []string{"xp_mult"}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/tool/remote-config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"live_version_tag":        "v1",
					"draft_revision":          2,
					"has_unpublished_changes": false,
					"draft":                   []any{map[string]any{"key": "xp_mult", "type": "number", "default_value": 2}},
					"live":                    []any{map[string]any{"key": "xp_mult", "type": "number", "default_value": 2}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/tool/remote-config/publish":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"live_version_tag": "v2", "setting_count": 1},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/tool/remote-config/rollback":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"rolled_back_to": 1, "version_tag": "v3"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/tool/remote-config/history":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"versions": []any{map[string]any{"version": 3, "version_tag": "v3", "is_live": true, "setting_count": 1}}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origAPI, origAccess, origSecret, origJSON := apiURL, accessToken, secretKey, jsonOutput
	t.Cleanup(func() {
		apiURL, accessToken, secretKey, jsonOutput = origAPI, origAccess, origSecret, origJSON
		rcFilePath, rcOutPath, rcPublish, rcDryRun, rcLiveOnly, rcNote, rcTargetVer, rcHistoryLimit = "", "", false, false, false, "", 0, 0
	})
	apiURL = srv.URL
	accessToken = "test-access"
	secretKey = "test-secret"
	jsonOutput = false

	tmpDir := t.TempDir()
	inPath := filepath.Join(tmpDir, "remote-config.json")
	if err := os.WriteFile(inPath, []byte(`{"settings":[{"key":"xp_mult","type":"number","default_value":2}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(tmpDir, "pulled.json")

	rcFilePath = inPath
	rcDryRun = true
	rcPublish = true
	rcNote = "CI push"
	if err := remoteConfigPushCmd.RunE(remoteConfigPushCmd, nil); err != nil {
		t.Fatalf("push failed: %v", err)
	}
	if lastBody["dry_run"] != true || lastBody["publish"] != true || lastBody["note"] != "CI push" {
		t.Fatalf("unexpected push body: %+v", lastBody)
	}

	rcOutPath = outPath
	rcLiveOnly = true
	if err := remoteConfigPullCmd.RunE(remoteConfigPullCmd, nil); err != nil {
		t.Fatalf("pull failed: %v", err)
	}
	pulled, err := os.ReadFile(outPath)
	if err != nil || !strings.Contains(string(pulled), `"xp_mult"`) {
		t.Fatalf("pulled file invalid: %q %v", string(pulled), err)
	}

	rcDryRun = false
	if err := remoteConfigPublishCmd.RunE(remoteConfigPublishCmd, nil); err != nil {
		t.Fatalf("publish failed: %v", err)
	}

	rcTargetVer = 1
	if err := remoteConfigRollbackCmd.RunE(remoteConfigRollbackCmd, nil); err != nil {
		t.Fatalf("rollback failed: %v", err)
	}

	rcHistoryLimit = 5
	if err := remoteConfigHistoryCmd.RunE(remoteConfigHistoryCmd, nil); err != nil {
		t.Fatalf("history failed: %v", err)
	}

	want := []string{
		"PUT /tool/remote-config",
		"GET /tool/remote-config",
		"POST /tool/remote-config/publish",
		"POST /tool/remote-config/rollback",
		"GET /tool/remote-config/history?limit=5",
	}
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Fatalf("seen = %v, want %v", seen, want)
	}
}
