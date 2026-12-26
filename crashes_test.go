package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

// fakeCrashService answers the /tool crash, symbol and build routes. Files are
// served from a second host, as the real service hands out storage links.
type fakeCrashService struct {
	t        *testing.T
	api      *httptest.Server
	files    *httptest.Server
	crashes  []map[string]any
	pages    []string // queries seen on /tool/crashes
	dumps    map[string][]byte
	conflict map[string]bool // dump not uploaded yet
}

func newFakeCrashService(t *testing.T) *fakeCrashService {
	f := &fakeCrashService{t: t, dumps: map[string][]byte{}, conflict: map[string]bool{}}
	f.files = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Secret-Key") != "" {
			t.Errorf("deploy key reached the file host")
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		switch {
		case strings.HasSuffix(name, ".dmp"):
			_, _ = w.Write(f.dumps[strings.TrimSuffix(name, ".dmp")])
		case strings.HasSuffix(name, ".log"):
			_, _ = w.Write([]byte("log of " + strings.TrimSuffix(name, ".log")))
		default:
			_, _ = w.Write(f.dumps[name])
		}
	}))
	f.api = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() { f.api.Close(); f.files.Close() })
	return f
}

func (f *fakeCrashService) client() *Client {
	return NewClient(f.api.URL+"/api/v1", "tok", testSecret)
}

func okJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
}

func errJSON(w http.ResponseWriter, status, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": map[string]any{"code": code, "message": msg}})
}

func (f *fakeCrashService) find(id string) map[string]any {
	for _, c := range f.crashes {
		if c["id"] == id {
			return c
		}
	}
	return nil
}

func (f *fakeCrashService) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Secret-Key") != testSecret || r.Header.Get("X-Access-Token") != "tok" {
		f.t.Errorf("%s: missing the deploy key", r.URL.Path)
	}
	p := strings.TrimPrefix(r.URL.Path, "/api/v1/tool")
	switch {
	case p == "/crashes":
		f.pages = append(f.pages, r.URL.RawQuery)
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit == 0 {
			limit = 100
		}
		start := 0
		if n := q.Get("next"); n != "" {
			start, _ = strconv.Atoi(n)
		}
		end := min(start+limit, len(f.crashes))
		data := map[string]any{"crashes": f.crashes[start:end], "count": end - start}
		if end < len(f.crashes) {
			data["next"] = strconv.Itoa(end)
		}
		okJSON(w, data)
	case strings.HasPrefix(p, "/crashes/"):
		parts := strings.Split(strings.TrimPrefix(p, "/crashes/"), "/")
		c := f.find(parts[0])
		if c == nil {
			errJSON(w, 404, 4040, "Crash not found")
			return
		}
		switch {
		case len(parts) == 1:
			okJSON(w, c)
		case parts[1] == "stack":
			if c["has_stack"] != true {
				errJSON(w, 404, 4041, "No stackwalk")
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("stack of " + parts[0]))
		case parts[1] == "download":
			kind := r.URL.Query().Get("kind")
			if kind == "dump" && f.conflict[parts[0]] {
				errJSON(w, 409, 4090, "Dump has not been uploaded yet")
				return
			}
			ext := map[string]string{"dump": ".dmp", "log": ".log"}[kind]
			okJSON(w, map[string]any{"kind": kind, "url": f.files.URL + "/" + parts[0] + ext, "expires_in": 3600})
		}
	case p == "/crash-groups":
		f.pages = append(f.pages, "groups?"+r.URL.RawQuery)
		okJSON(w, map[string]any{"groups": []any{map[string]any{"uid": "g1", "title": "NullRef", "count": 3, "installs": 2, "last_seen": "2026-11-30T00:00:00Z"}}})
	case p == "/crash-groups/g1/installs":
		f.pages = append(f.pages, r.URL.RawQuery)
		okJSON(w, map[string]any{"installs": []any{map[string]any{"reports": 2, "last_seen": "2026-11-30T00:00:00Z", "newest_report_id": "c1", "app_version": "1.0",
			"os": "windows", "arch": "x86_64", "gpu": "GPU \x1b[31m1", "country": "DE"}}, "total": 101, "reports_without_install": 1, "next_page": 2})
	case p == "/crash-overview":
		f.pages = append(f.pages, "overview?"+r.URL.RawQuery)
		okJSON(w, map[string]any{"totals": map[string]any{"reports": 17, "installs": 12, "problems": 3, "new_problems": 1}, "before": nil,
			"top": []any{map[string]any{"uid": "g1", "count": 9, "title": "Null \x1b[31mRef"}}, "new": []any{}, "returned": []any{}})
	case p == "/crash-setup":
		okJSON(w, map[string]any{"steps": []any{map[string]any{"step": "build", "at": "2026-12-01T04:00:00Z"}, map[string]any{"step": "stack", "at": nil}},
			"refusals": []any{map[string]any{"count": 6, "last_day": "2026-12-01", "message": "Unknown build.", "fix": "Register it."}}})
	case p == "/sessions":
		f.pages = append(f.pages, r.URL.RawQuery)
		okJSON(w, map[string]any{"sessions": []any{map[string]any{"id": "s1", "ending": "lost", "seconds": 90, "started_at": "2026-11-30T00:00:00Z", "app_version": "1.0",
			"platform": "windows", "arch": "x86_64", "scene": "Dock \x1b[31m", "crashes": 0, "errors": 2}}, "total": 101, "crash_free": 0.9999, "recording": true, "next_page": 2})
	case p == "/sessions/s1":
		okJSON(w, map[string]any{"session": map[string]any{"id": "s1", "ending": "crashed"}, "timeline_cut": true, "timeline": []any{
			map[string]any{"at": "2026-11-30T00:00:00Z", "kind": "event", "name": "session_start"},
			map[string]any{"at": "2026-11-30T00:01:30Z", "kind": "crash", "name": "", "title": "main", "report_id": "c1"}}})
	case p == "/crash-usage":
		okJSON(w, map[string]any{"limits": []any{map[string]any{"what": "reports", "sender": "game", "used": 1000, "limit": 1000, "room_at": "2026-12-01T04:00:00Z"}},
			"stored": 1000, "refused": 12, "reasons": []any{map[string]any{"count": 12, "last_day": "2026-11-30", "message": "The game reached its daily limit.", "fix": "Send fewer reports."}}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeCrashService) addCrash(id string, dump, log, stack bool) {
	f.crashes = append(f.crashes, map[string]any{"id": id, "build_id": "b1", "os": "windows", "arch": "x86_64", "timestamp": "2026-11-30T01:00:00Z",
		"group_id": "g1", "has_dump": dump, "has_log": log, "has_stack": stack})
	f.dumps[id] = []byte("MDMP-" + id)
}

func TestListCrashesFollowsCursorAndSendsFilters(t *testing.T) {
	f := newFakeCrashService(t)
	for i := 0; i < 5; i++ {
		f.addCrash("c"+strconv.Itoa(i), true, true, false)
	}
	rows, next, err := listCrashes(f.client(), crashFilter{Build: "b1", Group: "g1"}, 2, "", true, 0)
	if err != nil || len(rows) != 5 || next != "" {
		t.Fatalf("rows=%d next=%q err=%v", len(rows), next, err)
	}
	if len(f.pages) != 3 || !strings.Contains(f.pages[0], "build_id=b1") || !strings.Contains(f.pages[0], "group=g1") || !strings.Contains(f.pages[1], "next=2") {
		t.Fatalf("queries: %v", f.pages)
	}
	// One page, with a limit that stops --all early.
	f.pages = nil
	rows, next, err = listCrashes(f.client(), crashFilter{}, 100, "", false, 2)
	if err != nil || len(rows) != 2 || next != "2" {
		t.Fatalf("rows=%d next=%q err=%v", len(rows), next, err)
	}
	rows, _, _ = listCrashes(f.client(), crashFilter{}, 2, "", true, 3)
	if len(rows) != 3 {
		t.Fatalf("limit not honoured: %d", len(rows))
	}
}

func TestPullCrashSavesFilesKeepsExistingAndSkipsMissing(t *testing.T) {
	fastDownloads(t)
	f := newFakeCrashService(t)
	f.addCrash("full", true, true, true)
	f.addCrash("nodump", false, true, false)
	f.addCrash("late", true, false, false)
	f.conflict["late"] = true
	dir := t.TempDir()
	o := crashPullOpts{Dir: dir, MaxBytes: 1 << 20, Quiet: true}

	it := pullCrash(f.client(), "full", o)
	if len(it.Errors) != 0 || len(it.Files) != 4 {
		t.Fatalf("full: %+v", it)
	}
	for name, want := range map[string]string{"full-dump.dmp": "MDMP-full", "full-log.txt": "log of full", "full-stackwalk.txt": "stack of full"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	var meta map[string]any
	raw, _ := os.ReadFile(filepath.Join(dir, "full-crash.json"))
	if json.Unmarshal(raw, &meta) != nil || meta["id"] != "full" {
		t.Fatalf("crash.json: %s", raw)
	}

	again := pullCrash(f.client(), "full", o)
	if len(again.Files) != 0 || len(again.Kept) != 4 || len(again.Errors) != 0 {
		t.Fatalf("second pull should keep everything: %+v", again)
	}
	forced := pullCrash(f.client(), "full", crashPullOpts{Dir: dir, MaxBytes: 1 << 20, Quiet: true, Force: true})
	if len(forced.Files) != 4 {
		t.Fatalf("--force: %+v", forced)
	}

	nd := pullCrash(f.client(), "nodump", o)
	if len(nd.Errors) != 0 || len(nd.Skipped) != 2 {
		t.Fatalf("nodump: %+v", nd)
	}
	if _, err := os.Stat(filepath.Join(dir, "nodump-dump.dmp")); !os.IsNotExist(err) {
		t.Fatal("a dump that does not exist was written")
	}
	late := pullCrash(f.client(), "late", o)
	if len(late.Errors) != 0 || !strings.Contains(strings.Join(late.Skipped, ","), "not uploaded yet") {
		t.Fatalf("late: %+v", late)
	}
	f.conflict["late"] = false
	if again := pullCrash(f.client(), "late", o); len(again.Files) != 1 || again.Files[0] != "late-dump.dmp" {
		t.Fatalf("the next run should fetch the late dump: %+v", again)
	}

	missing := pullCrash(f.client(), "ghost", o)
	if len(missing.Errors) != 1 || !strings.Contains(missing.Errors[0], "retention window") {
		t.Fatalf("ghost: %+v", missing)
	}
}

func TestCrashIndexMergesRuns(t *testing.T) {
	dir := t.TempDir()
	if err := writeCrashIndex(dir, []crashPullItem{{ID: "a", Files: []string{"a-dump.dmp"}}, {ID: "b", Files: []string{}}}); err != nil {
		t.Fatal(err)
	}
	if err := writeCrashIndex(dir, []crashPullItem{{ID: "b", Files: []string{"b-log.txt"}}, {ID: "c", Files: []string{}}}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "index.json"))
	var idx struct {
		Crashes []crashPullItem `json:"crashes"`
	}
	if err := json.Unmarshal(raw, &idx); err != nil || len(idx.Crashes) != 3 {
		t.Fatalf("index: %s (%v)", raw, err)
	}
	if idx.Crashes[1].ID != "b" || len(idx.Crashes[1].Files) != 1 {
		t.Fatalf("b was not updated in place: %+v", idx.Crashes)
	}
}

func TestCrashIDValidation(t *testing.T) {
	for _, bad := range []string{"", "../x", "a/b", `a\b`, "a b", strings.Repeat("a", 65)} {
		if _, err := canonicalCrashID(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if id, err := canonicalCrashID(" 8d1f2c3e-0000-4000-8000-000000000000 "); err != nil || id != "8d1f2c3e-0000-4000-8000-000000000000" {
		t.Fatalf("%q %v", id, err)
	}
}

func runCrashPull(t *testing.T, f *fakeCrashService, dir string, args ...string) error {
	t.Helper()
	silenceCommandLogs(t)
	deployCmd(t, map[string]string{"BLAZIUM_ACCESS_TOKEN": "tok", "BLAZIUM_SECRET_KEY": testSecret, "BLAZIUM_API_URL": f.api.URL + "/api/v1", "BLAZIUM_UPLOAD_URL": f.api.URL + "/api/v1"})
	cmd := crashPullCmd
	t.Cleanup(func() {
		cmd.Flags().VisitAll(func(fl *pflag.Flag) { _ = fl.Value.Set(fl.DefValue); fl.Changed = false })
	})
	if err := cmd.Flags().Set("dir", dir); err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(args); i += 2 {
		if err := cmd.Flags().Set(strings.TrimPrefix(args[i], "--"), args[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	return cmd.RunE(cmd, nil)
}

func TestCrashesPullSinceContinuesPastFailuresAndExits2(t *testing.T) {
	fastDownloads(t)
	f := newFakeCrashService(t)
	f.addCrash("ok1", true, true, false)
	f.addCrash("bad", true, true, false)
	f.dumps["bad"] = nil
	dir := t.TempDir()
	// Make the dump of "bad" a directory so writing it fails; the rest must still be pulled.
	if err := os.MkdirAll(filepath.Join(dir, "bad-dump.dmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := runCrashPull(t, f, dir, "--since", "24h")
	if err == nil || exitCode(err) != exitAPI {
		t.Fatalf("want an exit-2 error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ok1-dump.dmp")); err != nil {
		t.Fatalf("the good crash was not pulled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "index.json")); err != nil {
		t.Fatalf("no index: %v", err)
	}
	if !strings.Contains(strings.Join(f.pages, "|"), "since=") {
		t.Fatalf("since not sent: %v", f.pages)
	}
}

func TestCrashFiltersReachTheService(t *testing.T) {
	f := newFakeCrashService(t)
	f.addCrash("c1", false, false, false)
	if err := runCrashPull(t, f, t.TempDir(), "--code", " 3F9A-01BC ", "--scene", "Dock & bay", "--country", "DE", "--same-install-as", "c1"); err != nil {
		t.Fatal(err)
	}
	if len(f.pages) != 1 || !strings.Contains(f.pages[0], "code=3F9A-01BC&country=DE") || !strings.Contains(f.pages[0], "same_install_as=c1&scene=Dock+%26+bay") {
		t.Fatalf("queries: %v", f.pages)
	}
}

func TestPlaySessionsInWords(t *testing.T) {
	f := newFakeCrashService(t)
	deployCmd(t, map[string]string{"BLAZIUM_ACCESS_TOKEN": "tok", "BLAZIUM_SECRET_KEY": testSecret, "BLAZIUM_API_URL": f.api.URL + "/api/v1", "BLAZIUM_UPLOAD_URL": f.api.URL + "/api/v1"})
	out := captureOutput(t, false)
	for flag, value := range map[string]string{"ending": "lost", "platform": " windows "} {
		if err := playSessionsCmd.Flags().Set(flag, value); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = playSessionsCmd.Flags().Set(flag, "") })
	}
	for _, args := range [][]string{nil, {"s1"}} {
		if err := playSessionsCmd.RunE(playSessionsCmd, args); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.pages) != 1 || f.pages[0] != "ending=lost&limit=100&page=1&platform=windows" {
		t.Fatalf("queries: %v", f.pages)
	}
	for _, want := range []string{"s1  2026-11-30T00:00:00Z  lost  90s  version=1.0", "101 session(s). 99.9% of the ended ones did not crash.", "More: --page 2",
		"2026-11-30T00:00:00Z  event  session_start", "crash  main  c1", "Only the first 500 events"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Error("a control character from a player's machine reached the terminal")
	}
	if err := playSessionsCmd.RunE(playSessionsCmd, []string{"../s1"}); exitCode(err) != exitUsage {
		t.Fatalf("want a usage error, got %v", err)
	}
}

func TestCrashGroupsInstallsAndUsageInWords(t *testing.T) {
	f := newFakeCrashService(t)
	deployCmd(t, map[string]string{"BLAZIUM_ACCESS_TOKEN": "tok", "BLAZIUM_SECRET_KEY": testSecret, "BLAZIUM_API_URL": f.api.URL + "/api/v1", "BLAZIUM_UPLOAD_URL": f.api.URL + "/api/v1"})
	out := captureOutput(t, false)
	for flag, value := range map[string]string{"search": " save&load ", "sort": "installs"} {
		if err := crashGroupsCmd.Flags().Set(flag, value); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = crashGroupsCmd.Flags().Set(flag, crashGroupsCmd.Flags().Lookup(flag).DefValue) })
	}
	for _, run := range []func() error{
		func() error { return crashGroupsCmd.RunE(crashGroupsCmd, nil) },
		func() error { return crashInstallsCmd.RunE(crashInstallsCmd, []string{"g1"}) },
		func() error { return crashUsageCmd.RunE(crashUsageCmd, nil) },
		func() error { return crashOverviewCmd.RunE(crashOverviewCmd, nil) },
		func() error { return crashSetupCmd.RunE(crashSetupCmd, nil) },
	} {
		if err := run(); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"Crashes        17", "No comparison", "Largest    g1  count=9", "stack    not yet", "Refused 6 time(s), last on 2026-12-01: Unknown build. Register it.", "count=3  installs=2", "reports=2", "newest=c1", "101 installation(s). 1 report(s) do not name one.", "More: --page 2",
		"1000 reports stored, 12 refused", "The game reached its daily limit. Send fewer reports."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if !slices.Contains(f.pages, "overview?days=7") {
		t.Errorf("queries: %v", f.pages)
	}
	if !slices.Contains(f.pages, "groups?q=save%26load&sort=installs") {
		t.Errorf("queries: %v", f.pages)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Error("a control character from a player's machine reached the terminal")
	}
	if err := crashInstallsCmd.RunE(crashInstallsCmd, []string{"../g1"}); exitCode(err) != exitUsage {
		t.Fatalf("want a usage error, got %v", err)
	}
}

func TestCrashesPullNeedsSomethingToPull(t *testing.T) {
	f := newFakeCrashService(t)
	err := runCrashPull(t, f, t.TempDir())
	var ue *usageError
	if err == nil || exitCode(err) != exitUsage {
		t.Fatalf("want a usage error, got %v (%T)", err, ue)
	}
}

func TestGetTextAndOldServiceError(t *testing.T) {
	f := newFakeCrashService(t)
	f.addCrash("c1", false, false, true)
	txt, err := f.client().GetText("/tool/crashes/c1/stack", 1<<20)
	if err != nil || txt != "stack of c1" {
		t.Fatalf("%q %v", txt, err)
	}
	_, err = f.client().GetText("/tool/crashes/c1/stack", 3)
	if err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("cap not enforced: %v", err)
	}
	// An older service has no route at all: a bare 404 with no error code.
	_, err = f.client().GetJSON("/tool/nothing-here")
	if got := friendlyCrashError(err).Error(); !strings.Contains(got, "does not have the crash routes yet") {
		t.Fatalf("old-service message: %s", got)
	}
}
