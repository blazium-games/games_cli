package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnginePublishedMatchesCatalog(t *testing.T) {
	if !enginePublished("web", "1", "custom") {
		t.Fatal("web/1/custom refused")
	}
	if !enginePublished("WEB", "1", "custom") {
		t.Fatal("engine compare is case sensitive")
	}
	if !enginePublished("phaser", "4.2.1", "browser") {
		t.Fatal("phaser version matched by * refused")
	}
	if enginePublished("web", "1", "custom_page") {
		t.Fatal("unpublished variant accepted")
	}
	if enginePublished("web", "1.0", "custom") {
		t.Fatal("1.0 accepted")
	}
	if enginePublished("web", "1", "Custom") {
		t.Fatal("variant compare folded case")
	}
	if !strings.Contains(webEngineList(), "web") || !strings.Contains(codeHints[4041], "reads the play session") || !strings.Contains(codeHints[4041], "not allowed") {
		t.Fatal(webEngineList(), codeHints[4041])
	}
	if strings.Contains(webVariantFlagHelp(), "web_nothreads_release") {
		t.Fatal(webVariantFlagHelp())
	}
}

func TestPageScanRefusesOutsideHostsAndSessionReads(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	clean := write("index.html", `<script src="app.js"></script><script src="https://api.blazium.online/v1"></script>`)
	if err := scanWebPack("web", []string{clean}, false, nil, false); err != nil {
		t.Fatal(err)
	}
	allowVerified := func(scheme, host, port string) bool {
		return scheme == "https" && host == "verified.example.com" && port == ""
	}
	framed := write("framed.html", `<iframe src="https://verified.example.com/play"></iframe>`)
	if err := scanWebPack("web", []string{framed}, false, allowVerified, false); err != nil {
		t.Fatal(err)
	}
	if err := scanWebPack("godot", []string{write("gone.html", `https://moth-lanterns.fly.dev`)}, false, nil, false); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		body string
	}{
		{"http.html", `http://api.blazium.online`},
		{"fly.js", `fetch("https://moth-lanterns.fly.dev/api")`},
		{"rel.css", `url(//cdn.example/a.png)`},
		{"evil.svg", `https://blazium.online.evil.example`},
		{"user.json", `{"u":"https://user@api.blazium.online"}`},
		{"token.html", `<meta name="play-token">`},
		{"base.html", `<base href="/">`},
		{"sw.js", `navigator.serviceWorker.register("sw.js")`},
		{"srcdoc.html", `<iframe srcdoc="<p>hi</p>">`},
		{"evil_iframe.html", `<iframe src="https://evil.example/">`},
		{"frame.html", `<frame src="about:blank">`},
		{"star.js", `parent.postMessage(msg, "*")`},
	}
	for _, tc := range cases {
		p := write(tc.name, tc.body)
		if err := scanWebPack("phaser", []string{p}, false, nil, false); err == nil {
			t.Fatalf("%s accepted", tc.name)
		}
	}
	license := write("phaser-license.txt", "https://moth-lanterns.fly.dev")
	page := write("ok.html", `<script src="https://sapi.blazium.online"></script>`)
	if err := scanWebPack("web", []string{page, license}, false, nil, false); err != nil {
		t.Fatal(err)
	}
	big := write("big.js", strings.Repeat("a", webTextFileLimit+1))
	if err := scanWebPack("web", []string{big}, false, nil, false); err == nil {
		t.Fatal("oversized script accepted")
	}
	reserved := write("play.js", "var x=1")
	if err := scanWebPack("web", []string{reserved}, false, nil, false); err == nil {
		t.Fatal("reserved play.js accepted")
	}
	if err := requireWebPack("web", "web", "1", "custom"); err != nil {
		t.Fatal(err)
	}
}

func TestHostAllowMatchesConnectSrc(t *testing.T) {
	allow := hostAllow(
		[]any{
			map[string]any{"host": "api.example.com", "state": "verified"},
			map[string]any{"host": "old.example.com", "state": "grandfathered"},
			map[string]any{"host": "wait.example.com", "state": "pending"},
			map[string]any{"host": "over.example.com", "state": "paused", "paused": true},
			map[string]any{"host": "studio.example", "wildcard": true, "state": "verified"},
			map[string]any{"host": "api.example.com", "port": "8443", "scheme": "wss", "state": "verified"},
		},
		[]any{map[string]any{"slug": "notes", "host": "notes.example.com", "wildcard": true}},
		[]any{"notes"},
	)
	ok := func(raw string) {
		t.Helper()
		if err := rejectPageText("app.js", []byte(raw), allow, false); err != nil {
			t.Fatal(err)
		}
	}
	no := func(raw string) {
		t.Helper()
		if err := rejectPageText("app.js", []byte(raw), allow, false); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	ok(`fetch("https://api.example.com/v1")`)
	ok(`fetch("wss://old.example.com/v1")`)
	ok(`fetch("https://cdn.studio.example/a.js")`)
	ok(`fetch("https://a.notes.example.com/v1")`)
	ok(`fetch("wss://api.example.com:8443/v1")`)
	no(`fetch("https://wait.example.com/v1")`)
	no(`fetch("https://over.example.com/v1")`)
	no(`fetch("https://studio.example/v1")`)
	no(`fetch("https://a.b.studio.example/v1")`)
	no(`fetch("https://api.example.com:8443/v1")`)
	no(`fetch("https://notes.example.com/v1")`)
	if err := rejectPageText("app.js", []byte(`fetch("https://api.example.com/v1")`), nil, true); err == nil || !strings.Contains(err.Error(), "could not be loaded") {
		t.Fatal(err)
	}
}
