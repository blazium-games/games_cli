package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCrashSetupMarker(t *testing.T) {
	t.Setenv("BLAZIUM_BEARER_TOKEN", "unused")
	t.Setenv("BLAZIUM_SECRET_KEY", "unused")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/v1/public/crashes" || r.Method != "POST" || r.Header.Get("X-App-Id") != "game" || r.Header.Get("X-Build-Id") != "1.0" {
			t.Error("wrong setup request")
		}
		for name := range r.Header {
			if strings.Contains(strings.ToLower(name), "auth") || strings.Contains(strings.ToLower(name), "secret") {
				t.Error(name)
			}
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"editor_test":true,"anonymous":true,"has_dump":false,"has_log":false}` {
			t.Error(string(b))
		}
		w.WriteHeader(201)
		fmt.Fprint(w, `{"ok":true,"id":"crash_1","build_id":"build","origin":"test"}`)
	}))
	defer server.Close()
	result, err := sendSetupTest(context.Background(), server.URL+"/api/v1/", "game", "1.0")
	if err != nil || result.ID != "crash_1" {
		t.Fatal(result, err)
	}
	for _, id := range []string{"", "header\nvalue", strings.Repeat("x", 65)} {
		if _, err := sendSetupTest(context.Background(), server.URL, "game", id); err == nil {
			t.Fatal("accepted invalid ID")
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestCrashSetupRefusals(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{201, `{}`, "receipt"}, {200, `{"ok":true,"id":"c","origin":"player","build_id":"b"}`, "receipt"}, {201, "garbage", "receipt"},
		{403, `{"error":{"code":4033}}`, "disabled"}, {403, "", "Builds"}, {429, "", "Daily limits"}, {500, "", "refused"},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
		_, err := sendSetupTest(context.Background(), s.URL, "a", "b")
		s.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d: %v", tc.status, err)
		}
	}
}
