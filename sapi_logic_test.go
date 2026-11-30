package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLogicNameRules(t *testing.T) {
	for _, ok := range []string{"craft", "nightly_cleanup", "my-endpoint", "a1", strings.Repeat("a", 64)} {
		if err := checkLogicName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Craft", "my.endpoint", "a b", "../x", "x.test", "lib", strings.Repeat("a", 65)} {
		if checkLogicName(bad) == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	for _, id := range append(append([]string{}, sapiStarterFeatures...), sapiCapabilityIDs...) {
		err := checkLogicName(id)
		if err == nil || !strings.Contains(err.Error(), "feature add") {
			t.Errorf("%s: a feature id must be refused with a pointer to feature add, got %v", id, err)
		}
	}
}

func TestAddLogicWritesEndpointTestAndHelpers(t *testing.T) {
	dir := t.TempDir()
	written, _, err := sapiAddLogic("craft", logicOpts{Dir: dir, Auth: "user", Methods: []string{"GET", "POST"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lib/router.luau", "lib/guard.luau", "craft.luau", "craft.test.luau"} {
		found := false
		for _, w := range written {
			found = found || w == want
		}
		if !found {
			t.Errorf("%s not written: %v", want, written)
		}
	}
	src, _ := os.ReadFile(filepath.Join(dir, "craft.luau"))
	for _, want := range []string{`require("lib.router")`, `actions["GET:"]`, `actions["POST:"]`, `auth = "user"`, `methods = { "GET", "POST" }`, "router.dispatch(actions)"} {
		if !strings.Contains(string(src), want) {
			t.Errorf("craft.luau lacks %s:\n%s", want, src)
		}
	}
	test, _ := os.ReadFile(filepath.Join(dir, "craft.test.luau"))
	for _, want := range []string{`t.call("craft"`, `user = "ada"`, `t.eq(r.status, 404)`, `answers_post`} {
		if !strings.Contains(string(test), want) {
			t.Errorf("craft.test.luau lacks %s:\n%s", want, test)
		}
	}
	// Existing files are not overwritten without --force; the lib/ helpers are left alone.
	if err := os.WriteFile(filepath.Join(dir, "lib", "router.luau"), []byte("-- mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sapiAddLogic("craft", logicOpts{Dir: dir, Auth: "user", Methods: []string{"GET"}}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second add: %v", err)
	}
	if _, _, err := sapiAddLogic("craft", logicOpts{Dir: dir, Auth: "anonymous", Methods: []string{"GET"}, Force: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "lib", "router.luau")); string(got) != "-- mine" {
		t.Fatal("--force replaced the pack's own lib/router.luau")
	}
	src, _ = os.ReadFile(filepath.Join(dir, "craft.luau"))
	if !strings.Contains(string(src), `auth = "anonymous"`) {
		t.Fatal("--force did not rewrite the file")
	}
}

func TestAddLogicRefusesFeatureIDsAndBadInput(t *testing.T) {
	dir := t.TempDir()
	base := logicOpts{Dir: dir, Auth: "user", Methods: []string{"GET"}}
	if _, _, err := sapiAddLogic("daily", base); err == nil || !strings.Contains(err.Error(), "feature id") {
		t.Fatalf("daily: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a refused name wrote files: %v", entries)
	}
	cases := map[string]logicOpts{
		"x": {Dir: dir, Auth: "user", Methods: []string{"GET"}, Cron: "0 0 * *"},
		"y": {Dir: dir, Auth: "user", Methods: []string{"POST"}, Cron: "0 0 * * *"},
		"z": {Dir: dir, Auth: "service", Methods: []string{"GET"}, Cron: "0 0 * * *"},
		"w": {Dir: dir, Auth: "service", Methods: []string{"POST"}, Cron: "0 0 * * $(x)"},
	}
	for name, o := range cases {
		if _, _, err := sapiAddLogic(name, o); err == nil {
			t.Errorf("%s should be refused: %+v", name, o)
		}
	}
	if _, err := parseLogicMethods("GET,TRACE"); err == nil {
		t.Fatal("TRACE accepted")
	}
	if m, err := parseLogicMethods("get, post,GET"); err != nil || len(m) != 2 {
		t.Fatalf("%v %v", m, err)
	}
}

func TestAddLogicScheduleAndSigned(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := sapiAddLogic("nightly", logicOpts{Dir: dir, Auth: "service", Methods: []string{"POST"}, Cron: "0 3 * * *"}); err != nil {
		t.Fatal(err)
	}
	src, _ := os.ReadFile(filepath.Join(dir, "nightly.luau"))
	for _, want := range []string{`schedule = { cron = "0 3 * * *" }`, `auth = "service"`, "guard.server(req)"} {
		if !strings.Contains(string(src), want) {
			t.Errorf("scheduled source lacks %s:\n%s", want, src)
		}
	}
	if _, _, err := sapiAddLogic("hook", logicOpts{Dir: dir, Auth: "signed", Methods: []string{"POST"}}); err != nil {
		t.Fatal(err)
	}
	src, _ = os.ReadFile(filepath.Join(dir, "hook.luau"))
	if !strings.Contains(string(src), `signed = { secret = "hook_hook" }`) {
		t.Fatalf("signed source:\n%s", src)
	}
	files, err := lobbyLuaFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	logics := scanLogics(files)
	if len(logics) != 2 || logics[0].Name != "hook" || logics[0].Auth != "signed" || !logics[0].Test ||
		logics[1].Kind != "scheduled" || logics[1].Schedule != "0 3 * * *" {
		t.Fatalf("scan: %+v", logics)
	}
}

func TestScanLogicsMarksFeatures(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := sapiScaffold(dir, []string{"daily"}, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sapiAddLogic("craft", logicOpts{Dir: dir, Auth: "user", Methods: []string{"GET"}}); err != nil {
		t.Fatal(err)
	}
	files, _ := lobbyLuaFiles(dir)
	byName := map[string]logicInfo{}
	for _, l := range scanLogics(files) {
		byName[l.Name] = l
	}
	if byName["daily"].Kind != "feature" || byName["daily"].Feature != "daily" || byName["craft"].Kind != "custom" {
		t.Fatalf("kinds: %+v", byName)
	}
	if len(featureNamedFileNotes(files)) != 0 {
		t.Fatalf("the unmodified starter should not be noted: %v", featureNamedFileNotes(files))
	}
	files = append(files, lobbyFile{name: "wheel.luau", body: []byte(`return { auth = "user", handler = function() end }`)})
	notes := featureNamedFileNotes(files)
	if len(notes) != 1 || !strings.Contains(notes[0], "wheel.luau") {
		t.Fatalf("notes: %v", notes)
	}
}

func TestCallLogicPath(t *testing.T) {
	good := map[string]string{"craft": "craft", "/craft/": "craft", "daily/status": "daily/status", "craft/make/sword?x=1&y=2": "craft/make/sword?x=1&y=2"}
	for in, want := range good {
		if got, err := callLogicPath(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "Craft", "a/../b", "craft/..", "craft//x", "../craft", "craft/a b", "craft?%zz"} {
		if _, err := callLogicPath(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestSapiCallSendsKeyOnlyToTheHostAndNeverFollowsRedirects(t *testing.T) {
	var other int
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { other++ }))
	defer otherSrv.Close()
	var got http.Header
	var path, query, method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/"+testGameUID+"/jump" {
			http.Redirect(w, r, otherSrv.URL+"/steal", http.StatusFound)
			return
		}
		got, path, query, method = r.Header.Clone(), r.URL.Path, r.URL.RawQuery, r.Method
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"made":1}}`))
	}))
	defer srv.Close()
	base := srv.URL + "/v1"
	status, body, err := sapiCall(base, testGameUID, "craft/make?x=1", "POST", "srv-key-123", "player-1", "beta", "idem-1", []byte(`{"a":1}`), 5*time.Second)
	if err != nil || status != 200 || !strings.Contains(string(body), "made") {
		t.Fatalf("%d %s %v", status, body, err)
	}
	if got.Get("X-Sapi-Key") != "srv-key-123" || got.Get("X-Sapi-User") != "player-1" || got.Get("X-Blazium-Channel") != "beta" ||
		got.Get("Idempotency-Key") != "idem-1" || got.Get("Content-Type") != "application/json" {
		t.Fatalf("headers: %v", got)
	}
	if got.Get("X-Secret-Key") != "" || got.Get("X-Access-Token") != "" {
		t.Fatal("deploy key headers were sent to the Scripted API")
	}
	if method != "POST" || path != "/v1/"+testGameUID+"/craft/make" || query != "x=1" {
		t.Fatalf("request: %s %s?%s", method, path, query)
	}
	status, _, err = sapiCall(base, testGameUID, "jump", "GET", "srv-key-123", "", "", "", nil, 5*time.Second)
	if err != nil || status != http.StatusFound || other != 0 {
		t.Fatalf("redirect was followed or hidden: status=%d other=%d err=%v", status, other, err)
	}
}

func TestSapiCallNetworkErrorDoesNotLeakKey(t *testing.T) {
	_, _, err := sapiCall("http://127.0.0.1:1/v1", testGameUID, "craft", "GET", "srv-key-secret-1", "", "", "", nil, 2*time.Second)
	var ne *networkError
	if !errors.As(err, &ne) || exitCode(err) != exitNetwork {
		t.Fatalf("want a network error, got %v", err)
	}
	if strings.Contains(err.Error(), "srv-key-secret-1") {
		t.Fatalf("the key is in the error: %v", err)
	}
}

func TestSapiAnswerErrorCarriesKeyAndExits2(t *testing.T) {
	err := sapiAnswerError(403, map[string]any{"ok": false, "error": map[string]any{"key": "forbidden", "message": "service only"}})
	if exitCode(err) != exitAPI || !strings.Contains(err.Error(), "forbidden: service only") {
		t.Fatalf("%v", err)
	}
	if err := sapiAnswerError(502, "bad gateway"); exitCode(err) != exitAPI {
		t.Fatalf("%v", err)
	}
}

func TestSapiKeyIsNotAFlagAndMustBeSet(t *testing.T) {
	if sapiCallCmd.Flags().Lookup("sapi-key") != nil || sapiCallCmd.Flags().Lookup("key") != nil {
		t.Fatal("the server key must not be a flag value")
	}
	t.Setenv(sapiKeyEnv, "")
	_, err := sapiKeyFrom(sapiCallCmd)
	if err == nil || exitCode(err) != exitUsage || !strings.Contains(err.Error(), sapiKeyEnv) {
		t.Fatalf("%v", err)
	}
	t.Setenv(sapiKeyEnv, " from-env-key ")
	if k, err := sapiKeyFrom(sapiCallCmd); err != nil || k != "from-env-key" {
		t.Fatalf("%q %v", k, err)
	}
	t.Setenv(sapiURLEnv, "http://sapi.example.com/v1")
	if _, err := sapiCallBase(); err == nil {
		t.Fatal("a plain http base URL was accepted")
	}
	t.Setenv(sapiURLEnv, "")
	if b, err := sapiCallBase(); err != nil || b != sapiDefaultCallURL {
		t.Fatalf("%q %v", b, err)
	}
}

const testGameUID = "5f1c2d3e-0000-4000-8000-000000000000"
