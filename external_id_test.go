package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
)

func TestValidateExternalID(t *testing.T) {
	for _, v := range []string{
		"", // unset
		"a",
		"0123abc",
		"9f8e7d6c5b4a39281706f5e4d3c2b1a098765432",
		"v1.4.2+build.17",
		"Release_2026-12.rc1",
		"A" + strings.Repeat("z", 63),
	} {
		if err := validateExternalID("external_id", v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	for _, v := range []string{
		" abc",
		"abc ",
		"abc\n",
		"\tabc",
		"-abc",
		".abc",
		"_abc",
		"+abc",
		"a/b",
		"a b",
		"a:b",
		"a\x00b",
		"café",
		"ａbc", // fullwidth a
		"A" + strings.Repeat("z", 64),
	} {
		if err := validateExternalID("external_id", v); exitCode(err) != exitUsage {
			t.Errorf("%q: err = %v, want a usage error", v, err)
		}
	}
}

func TestParseSpecsReadExternalID(t *testing.T) {
	build := writeYAML(t, `version: v1
spec: build
asset:
  title: T
  type: game
  description: D
  version: "1.0.0"
  external_id: "0123abc"
`)
	cfg, err := ParseYAML(build)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BuildAsset.ExternalID != "0123abc" {
		t.Fatalf("build external_id = %q", cfg.BuildAsset.ExternalID)
	}

	files := writeYAML(t, `version: v1
spec: addfiles
asset:
  type: game
  version: "1.0.0"
  os: linux
  arch: x86_64
  channel: stable
  external_id: v1.4.2+build.17
  files:
    - file: a.bin
`)
	fcfg, err := ParseYAML(files)
	if err != nil {
		t.Fatal(err)
	}
	if fcfg.FilesAsset.ExternalID != "v1.4.2+build.17" {
		t.Fatalf("addfiles external_id = %q", fcfg.FilesAsset.ExternalID)
	}

	// Left out, it stays empty.
	plain := writeYAML(t, "version: v1\nspec: build\nasset:\n  title: T\n  type: game\n  description: D\n  version: '1'\n")
	if cfg, err := ParseYAML(plain); err != nil || cfg.BuildAsset.ExternalID != "" {
		t.Fatalf("no external_id: %+v %v", cfg, err)
	}
}

func TestParseSpecsRejectBadExternalID(t *testing.T) {
	build := "version: v1\nspec: build\nasset:\n  title: T\n  type: game\n  description: D\n  version: '1'\n"
	files := "version: v1\nspec: addfiles\nasset:\n  type: game\n  version: '1'\n  os: linux\n  arch: x86_64\n  channel: stable\n  files:\n    - file: a.bin\n"
	for name, extra := range map[string]string{
		"unquoted number": "  external_id: 0123456\n",
		"unquoted float":  "  external_id: 1e10\n",
		"bool":            "  external_id: true\n",
		"list":            "  external_id: [a]\n",
		"padded":          "  external_id: \" abc\"\n",
		"slash":           "  external_id: \"feature/x\"\n",
		"too long":        "  external_id: \"" + strings.Repeat("a", 65) + "\"\n",
	} {
		for spec, base := range map[string]string{"build": build, "addfiles": files} {
			if _, err := ParseYAML(writeYAML(t, base+extra)); exitCode(err) != exitUsage {
				t.Errorf("%s %s: err = %v, want a usage error", spec, name, err)
			}
		}
	}
}

func TestExternalIDFlag(t *testing.T) {
	newCmd := func() *cobra.Command {
		cmd := &cobra.Command{}
		addExternalIDFlag(cmd)
		return cmd
	}

	if got, err := externalIDFromCmd(newCmd(), "from-file"); err != nil || got != "from-file" {
		t.Fatalf("no flag should keep the file's value, got %q %v", got, err)
	}
	if got, err := externalIDFromCmd(newCmd(), ""); err != nil || got != "" {
		t.Fatalf("no flag and no file value should stay unset, got %q %v", got, err)
	}

	cmd := newCmd()
	if err := cmd.Flags().Set("external-id", "abc123"); err != nil {
		t.Fatal(err)
	}
	if got, err := externalIDFromCmd(cmd, "from-file"); err != nil || got != "abc123" {
		t.Fatalf("flag should win over the file, got %q %v", got, err)
	}

	for _, bad := range []string{"", " abc123", "abc123 ", "abc123\n", "-abc", "a b"} {
		cmd := newCmd()
		if err := cmd.Flags().Set("external-id", bad); err != nil {
			t.Fatal(err)
		}
		got, err := externalIDFromCmd(cmd, "from-file")
		if exitCode(err) != exitUsage {
			t.Errorf("--external-id %q: got %q, err = %v; want a usage error and no trimming", bad, got, err)
		}
	}

	for _, c := range []*cobra.Command{buildCmd, addfilesCmd} {
		if c.Flags().Lookup("external-id") == nil {
			t.Errorf("%s has no --external-id", c.Name())
		}
	}
}

// buildRecorder is a local stand-in for /tool/upload/build that records each
// request body and answers with a fresh UUID build_id.
type buildRecorder struct {
	mu     sync.Mutex
	bodies []map[string]any
	echo   bool
}

func (b *buildRecorder) server(t *testing.T, existing []any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tool/upload/build":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode: %v", err)
			}
			b.mu.Lock()
			b.bodies = append(b.bodies, body)
			n := len(b.bodies)
			b.mu.Unlock()
			data := map[string]any{"build_id": []string{
				"11111111-1111-4111-8111-111111111111",
				"22222222-2222-4222-8222-222222222222",
			}[(n-1)%2], "app_id": "app"}
			if v, ok := body["external_id"]; ok && b.echo {
				data["external_id"] = v
			}
			okJSON(w, data)
		case "/tool/builds":
			okJSON(w, map[string]any{"builds": existing})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// captureOutput returns what goes to stdout: progress lines without --json,
// only the result object with it. stderr is discarded.
func captureOutput(t *testing.T, asJSON bool) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	oldOut, oldErr, oldJSON := stdout, stderr, jsonOutput
	stdout, stderr, jsonOutput = &buf, io.Discard, asJSON
	t.Cleanup(func() { stdout, stderr, jsonOutput = oldOut, oldErr, oldJSON })
	return &buf
}

func TestProcessBuildSendsExternalIDOnlyWhenSet(t *testing.T) {
	asset := func(ext string) *ParsedConfig {
		return &ParsedConfig{Spec: "build", BuildAsset: &BuildAsset{
			Title: "T", Type: "game", Description: "D", Version: "1.0.0", ExternalID: ext,
			Platforms: []PlatformSpec{{OS: "windows", Arch: "x86_64"}, {OS: "linux", Arch: "x86_64"}},
		}}
	}

	// Default behavior: no external_id key at all.
	captureOutput(t, false)
	rec := &buildRecorder{}
	if err := ProcessBuild(testClient(rec.server(t, nil).URL), asset("")); err != nil {
		t.Fatal(err)
	}
	if len(rec.bodies) != 2 {
		t.Fatalf("requests = %d, want one per platform", len(rec.bodies))
	}
	for _, body := range rec.bodies {
		if _, ok := body["external_id"]; ok {
			t.Fatalf("external_id sent without being set: %v", body)
		}
		if _, ok := body["build_id"]; ok {
			t.Fatalf("the CLI must not choose build_id: %v", body)
		}
	}

	// Set: every platform build carries the same value, and build_id is still the service's UUID.
	out := captureOutput(t, true)
	rec = &buildRecorder{}
	if err := ProcessBuild(testClient(rec.server(t, nil).URL), asset("v1.4.2+build.17")); err != nil {
		t.Fatal(err)
	}
	if len(rec.bodies) != 2 {
		t.Fatalf("requests = %d", len(rec.bodies))
	}
	for i, body := range rec.bodies {
		if body["external_id"] != "v1.4.2+build.17" || body["os"] != []string{"windows", "linux"}[i] {
			t.Fatalf("body %d = %v", i, body)
		}
		if _, ok := body["build_id"]; ok {
			t.Fatalf("the CLI must not choose build_id: %v", body)
		}
	}
	var res struct {
		Builds []buildResult `json:"builds"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("json output %q: %v", out.String(), err)
	}
	if len(res.Builds) != 2 || !validUID(res.Builds[0].BuildID) || res.Builds[0].BuildID == res.Builds[1].BuildID ||
		res.Builds[0].ExternalID != "v1.4.2+build.17" || res.Builds[1].ExternalID != "v1.4.2+build.17" {
		t.Fatalf("builds = %+v", res.Builds)
	}
}

func TestProcessBuildRejectsBadExternalIDBeforeSending(t *testing.T) {
	captureOutput(t, false)
	rec := &buildRecorder{}
	cfg := &ParsedConfig{Spec: "build", BuildAsset: &BuildAsset{
		Title: "T", Type: "game", Description: "D", Version: "1.0.0", ExternalID: "abc ", OS: "windows",
	}}
	if err := ProcessBuild(testClient(rec.server(t, nil).URL), cfg); exitCode(err) != exitUsage {
		t.Fatalf("err = %v, want a usage error", err)
	}
	if len(rec.bodies) != 0 || cfg.BuildAsset.ExternalID != "abc " {
		t.Fatalf("sent %d requests; external_id = %q (must not be trimmed)", len(rec.bodies), cfg.BuildAsset.ExternalID)
	}

	files := &ParsedConfig{Spec: "addfiles", FilesAsset: &FilesAsset{
		Type: "game", Version: "1.0.0", OS: "linux", Arch: "x86_64", Channel: "stable", ExternalID: "-x",
		Files: []FileEntry{{File: "missing.bin"}},
	}}
	if err := ProcessFiles(testClient(rec.server(t, nil).URL), files, false); exitCode(err) != exitUsage || !strings.Contains(err.Error(), "external_id") {
		t.Fatalf("addfiles err = %v, want an external_id usage error", err)
	}
	if len(rec.bodies) != 0 {
		t.Fatalf("addfiles sent %d build requests", len(rec.bodies))
	}
}

func TestPlatformBuildExternalID(t *testing.T) {
	p := PlatformSpec{OS: "windows", Arch: "x86_64", Channel: "stable"}

	// New build without one: the request is unchanged.
	captureOutput(t, false)
	rec := &buildRecorder{}
	srv := rec.server(t, nil)
	data, err := platformBuild(testClient(srv.URL), &FilesAsset{Type: "game", Version: "1.0.0"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rec.bodies[0]["external_id"]; ok || !validUID(responseBuildID(data)) {
		t.Fatalf("body = %v, data = %v", rec.bodies[0], data)
	}

	// New build with one: sent alongside the platform.
	rec = &buildRecorder{echo: true}
	srv = rec.server(t, nil)
	data, err = platformBuild(testClient(srv.URL), &FilesAsset{Type: "game", Version: "1.0.0", ExternalID: "0123abc"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if b := rec.bodies[0]; b["external_id"] != "0123abc" || b["os"] != "windows" || b["channel"] != "stable" {
		t.Fatalf("body = %v", b)
	}
	if resultExternalID(data, "") != "0123abc" || !validUID(responseBuildID(data)) {
		t.Fatalf("data = %v", data)
	}

	// Reused build: nothing is registered, and a different value is reported, not sent.
	out := captureOutput(t, false)
	existing := []any{map[string]any{"build_id": "33333333-3333-4333-8333-333333333333", "version": "1.0.0", "build_type": "game",
		"os": "windows", "arch": "x86_64", "channel": "stable", "external_id": "oldsha"}}
	rec = &buildRecorder{}
	srv = rec.server(t, existing)
	data, err = platformBuild(testClient(srv.URL), &FilesAsset{Type: "game", Version: "1.0.0", ExternalID: "newsha"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.bodies) != 0 || responseBuildID(data) != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("registered %d builds, data = %v", len(rec.bodies), data)
	}
	if !strings.Contains(out.String(), "external_id newsha differs") || !strings.Contains(out.String(), `"oldsha"`) {
		t.Fatalf("missing reuse warning: %q", out.String())
	}

	// Reused build with the same value: no warning.
	out = captureOutput(t, false)
	if _, err := platformBuild(testClient(srv.URL), &FilesAsset{Type: "game", Version: "1.0.0", ExternalID: "oldsha"}, p); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "external_id") {
		t.Fatalf("unexpected warning: %q", out.String())
	}
}

func TestAddExternalIDOnlyWhenSet(t *testing.T) {
	req := map[string]any{}
	addExternalID(req, "")
	if len(req) != 0 {
		t.Fatalf("empty external_id added %v", req)
	}
	addExternalID(req, "abc")
	if req["external_id"] != "abc" {
		t.Fatalf("req = %v", req)
	}
}
