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
	if !strings.Contains(webEngineList(), "web") || !strings.Contains(codeHints[4041], "reads the play session") || !strings.Contains(codeHints[4041], "outside Blazium") {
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
	if err := scanWebPack("web", []string{clean}, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := scanWebPack("godot", []string{write("gone.html", `https://moth-lanterns.fly.dev`)}, false, nil); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		body string
	}{
		{"http.html", `http://api.blazium.online`},
		{"fly.js", `https://moth-lanterns.fly.dev/api`},
		{"rel.css", `url(//cdn.example/a.png)`},
		{"evil.svg", `https://blazium.online.evil.example`},
		{"user.json", `{"u":"https://user@api.blazium.online"}`},
		{"token.html", `<meta name="play-token">`},
		{"base.html", `<base href="/">`},
		{"sw.js", `navigator.serviceWorker.register("sw.js")`},
		{"frame.html", `<iframe src="about:blank">`},
		{"star.js", `parent.postMessage(msg, "*")`},
	}
	for _, tc := range cases {
		p := write(tc.name, tc.body)
		if err := scanWebPack("phaser", []string{p}, false, nil); err == nil {
			t.Fatalf("%s accepted", tc.name)
		}
	}
	license := write("phaser-license.txt", "https://moth-lanterns.fly.dev")
	page := write("ok.html", `<script src="https://sapi.blazium.online"></script>`)
	if err := scanWebPack("web", []string{page, license}, false, nil); err != nil {
		t.Fatal(err)
	}
	big := write("big.js", strings.Repeat("a", webTextFileLimit+1))
	if err := scanWebPack("web", []string{big}, false, nil); err == nil {
		t.Fatal("oversized script accepted")
	}
	reserved := write("play.js", "var x=1")
	if err := scanWebPack("web", []string{reserved}, false, nil); err == nil {
		t.Fatal("reserved play.js accepted")
	}
	if err := requireWebPack("web", "web", "1", "custom"); err != nil {
		t.Fatal(err)
	}
}
