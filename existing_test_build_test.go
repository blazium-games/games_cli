package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func personalTestFiles() *ParsedConfig {
	return &ParsedConfig{Spec: "addfiles", FilesAsset: &FilesAsset{
		Type: "game", Version: "1.0.0", OS: "windows", Arch: "x86_64", Channel: "dev",
		Files: []FileEntry{{File: "art.txt"}},
	}}
}

func TestExistingTestBuildOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("art.txt", []byte("sample texture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status, code int
		reason       string
	}{
		{200, 0, "accepted"}, {401, 4022, "revoked"}, {403, 4030, "wrong scope"}, {404, 4039, "missing"}, {409, 4099, "changed"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/tool/upload/files" || r.Method != http.MethodPost {
					t.Error("unexpected operation")
					http.NotFound(w, r)
					return
				}
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				for k, v := range map[string]string{"version": "1.0.0", "build_type": "game", "build": "1.0.0 windows/x86_64", "os": "windows", "arch": "x86_64", "channel": "dev", "app": "client"} {
					if r.FormValue(k) != v {
						t.Errorf("wrong %s", k)
					}
				}
				if _, ok := r.MultipartForm.Value["build_id"]; ok {
					t.Error("conflicting target selectors")
				}
				if r.Header.Get("Idempotency-Key") == "" || len(r.MultipartForm.File["file"]) != 1 {
					t.Error("missing retry identity or file")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if tc.status != 200 {
					fmt.Fprintf(w, `{"success":false,"error":{"code":%d,"message":"declined"}}`, tc.code)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]string{"file_uid": "sample", "build_id": "pinned", "status": "clean"}})
			}))
			defer server.Close()
			cfg := personalTestFiles()
			cfg.FilesAsset.App = &AppSpec{ID: "client"}
			err := processFiles(NewClient(server.URL, "upl_fixture", "unused"), cfg, false, true)
			if requests.Load() != 1 {
				t.Fatalf("%d requests, want one direct transfer", requests.Load())
			}
			if tc.status == 200 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var api *apiError
			if !errors.As(err, &api) || api.Status != tc.status || api.Code != tc.code {
				t.Fatalf("did not preserve refusal: %v", err)
			}
			if tc.status == 404 && !strings.Contains(err.Error(), "project owner") {
				t.Error("missing owner guidance")
			}
		})
	}
}

func TestExistingTestBuildRestrictions(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		opted       bool
		tweak       func(*FilesAsset)
	}{
		{"implicit", "upl_fixture", false, nil},
		{"deploy key", "project", true, nil},
		{"stable", "upl_fixture", true, func(a *FilesAsset) { a.Channel = "stable" }},
		{"custom", "upl_fixture", true, func(a *FilesAsset) { a.Channel = "other" }},
		{"missing version", "upl_fixture", true, func(a *FilesAsset) { a.Version = "" }},
		{"padded type", "upl_fixture", true, func(a *FilesAsset) { a.Type = "game " }},
		{"symbols", "upl_fixture", true, func(a *FilesAsset) { a.Symbols = "art.sym" }},
		{"store settings", "upl_fixture", true, func(a *FilesAsset) { a.ForSale = true }},
		{"build metadata", "upl_fixture", true, func(a *FilesAsset) { a.EngineVersion = "1.0" }},
		{"renaming a target", "upl_fixture", true, func(a *FilesAsset) { a.App = &AppSpec{ID: "client", Name: "Rename"} }},
		{"web", "upl_fixture", true, func(a *FilesAsset) { a.OS = "web" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := personalTestFiles()
			if tc.tweak != nil {
				tc.tweak(cfg.FilesAsset)
			}
			err := processFiles(NewClient("http://127.0.0.1:1", tc.token, "unused"), cfg, false, tc.opted)
			var usage *usageError
			if !errors.As(err, &usage) {
				t.Fatalf("expected a local usage error, got %v", err)
			}
		})
	}
	if _, err := uploadBuildFile(nil, buildFileUpload{Size: 1, BuildID: "other", Existing: &testBuildTarget{Kind: "game", Version: "1.0.0"}}); err == nil || !strings.Contains(err.Error(), "one upload target") {
		t.Fatal("ambiguous target accepted")
	}
	if addfilesCmd.Flags().Lookup("existing-test-build") == nil || !strings.Contains(addfilesCmd.Long, "project owner must") || !strings.Contains(addfilesCmd.Example, "--existing-test-build") {
		t.Fatal("missing instructions for existing test builds")
	}
}
