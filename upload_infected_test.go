package main

import (
	"errors"
	"strings"
	"testing"
)

func TestInfectedUploadNamesFileSignatureAndSHA(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	data := map[string]any{
		"status": "infected",
		"error":  "the file was rejected by the virus scan: DVD Dash.scr (Win.Trojan.Screensaver-1)",
		"virus_details": []any{
			map[string]any{"file_path": "DVD Dash.scr", "virus_name": "Win.Trojan.Screensaver-1", "file_sha256": sha},
		},
	}
	_, err := classifyUpload(data)
	var ae *apiError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want apiError", err)
	}
	for _, want := range []string{"DVD Dash.scr", "Win.Trojan.Screensaver-1", "sha256: " + sha, "false positive"} {
		if !strings.Contains(ae.Message, want) {
			t.Fatalf("message %q missing %q", ae.Message, want)
		}
	}
}

func TestInfectedUploadWithoutDetailsKeepsServiceMessage(t *testing.T) {
	data := map[string]any{"status": "infected", "error": "the file was rejected by the virus scan"}
	_, err := classifyUpload(data)
	var ae *apiError
	if !errors.As(err, &ae) || ae.Message != "the file was rejected by the virus scan" {
		t.Fatalf("err = %v", err)
	}
}
