package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeployClientBearerTokenFallback(t *testing.T) {
	var gotAuth, gotGameUID, gotAccess string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotGameUID = r.Header.Get("X-Game-UID")
		gotAccess = r.Header.Get("X-Access-Token")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{}}`))
	}))
	defer srv.Close()

	t.Setenv("BLAZIUM_BEARER_TOKEN", "dev-jwt-token-123")
	t.Setenv("BLAZIUM_GAME_UID", "game-uid-abc")

	cmd := deployCmd(t, map[string]string{
		"BLAZIUM_API_URL":    srv.URL + "/api/v1",
		"BLAZIUM_UPLOAD_URL": srv.URL + "/api/v1",
	})
	c, err := deployClient(cmd)
	if err != nil {
		t.Fatalf("deployClient with bearer: %v", err)
	}
	req, err := c.newRequest(http.MethodGet, srv.URL+"/api/v1/test", nil)
	if err != nil {
		t.Fatalf("newRequest: %v", err)
	}
	if _, _, err := c.do(req); err != nil {
		t.Fatalf("do: %v", err)
	}
	if gotAuth != "Bearer dev-jwt-token-123" {
		t.Fatalf("got Authorization=%q, want Bearer dev-jwt-token-123", gotAuth)
	}
	if gotGameUID != "game-uid-abc" {
		t.Fatalf("got X-Game-UID=%q, want game-uid-abc", gotGameUID)
	}
	if gotAccess != "" {
		t.Fatalf("expected empty X-Access-Token when using bearer auth, got %q", gotAccess)
	}
}
