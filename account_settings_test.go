package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

// runCLI runs the real command tree, so flags and environment variables are
// read the way they are in a shell.
func runCLI(t *testing.T, env map[string]string, args ...string) (string, error) {
	t.Helper()
	for _, k := range []string{"BLAZIUM_ACCESS_TOKEN", "BLAZIUM_SECRET_KEY", "BLAZIUM_BEARER_TOKEN", "BLAZIUM_GAME_UID", "BLAZIUM_API_URL", "BLAZIUM_UPLOAD_URL"} {
		t.Setenv(k, env[k])
	}
	viper.Reset()
	pf := rootCmd.PersistentFlags()
	for key, name := range map[string]string{"access": "access", "secret": "secret", "url": "url", "upload": "upload", "game_uid": "game"} {
		viper.BindPFlag(key, pf.Lookup(name))
	}
	cmd, _, err := rootCmd.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	reset := func(f *pflag.Flag) {
		if f.Changed {
			// The default of a list is not a text that Set reads.
			if list, ok := f.Value.(pflag.SliceValue); ok {
				_ = list.Replace(nil)
			} else {
				_ = f.Value.Set(f.DefValue)
			}
			f.Changed = false
		}
	}
	pf.VisitAll(reset) // A test that does not use runCLI may have left --url set.
	var out, errOut bytes.Buffer
	oldOut, oldErr, oldDelay := stdout, stderr, retryDelay
	stdout, stderr = &out, &errOut
	retryDelay = func(int) time.Duration { return 0 }
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	defer func() {
		stdout, stderr, retryDelay = oldOut, oldErr, oldDelay
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
		cmd.Flags().VisitAll(reset)
		pf.VisitAll(reset)
	}()
	rootCmd.SetArgs(args)
	err = rootCmd.Execute()
	return out.String() + errOut.String(), err
}

func tempFile(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type seenRequest struct {
	method, path, auth, access string
	body                       map[string]any
	size                       int
}

// settingsServer answers with reply and records what it was sent.
func settingsServer(t *testing.T, reply func(n int, r seenRequest) (int, string)) (string, *[]seenRequest) {
	t.Helper()
	var seen []seenRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got := seenRequest{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), access: r.Header.Get("X-Access-Token"), size: len(raw)}
		_ = json.Unmarshal(raw, &got.body)
		seen = append(seen, got)
		status, body := reply(len(seen), got)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/api/v1", &seen
}

const progressYML = `spec: progress
presence_writers: [client]
achievements:
  - slug: first_win
    name: First win
stats:
  - {slug: score, name: Score, op: max, writers: [client]}
`

func TestProgressApplyUsesTheLoginAndNeverTheDeployKey(t *testing.T) {
	base, seen := settingsServer(t, func(int, seenRequest) (int, string) { return 200, `{"success":true,"data":{}}` })
	file := tempFile(t, "progress.yml", progressYML)
	deployKey := map[string]string{"BLAZIUM_ACCESS_TOKEN": "access", "BLAZIUM_SECRET_KEY": "secret", "BLAZIUM_API_URL": base, "BLAZIUM_GAME_UID": "g1"}

	_, err := runCLI(t, deployKey, "progress", "apply", "--file", file)
	if exitCode(err) != exitUsage || err == nil || !strings.Contains(err.Error(), "mcp:catalog.write") || !strings.Contains(err.Error(), "BLAZIUM_BEARER_TOKEN") {
		t.Fatalf("err = %v", err)
	}
	if len(*seen) != 0 {
		t.Fatalf("a deploy key reached the service: %+v", *seen)
	}

	deployKey["BLAZIUM_BEARER_TOKEN"] = "login-token"
	out, err := runCLI(t, deployKey, "progress", "apply", "--file", file)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range *seen {
		paths = append(paths, r.method+" "+r.path)
		if r.auth != "Bearer login-token" || r.access != "" {
			t.Fatalf("credentials = %+v", r)
		}
	}
	want := "PUT /api/v1/private/games/g1/achievements,PUT /api/v1/private/games/g1/stats,PUT /api/v1/private/games/g1/presence-writers"
	if strings.Join(paths, ",") != want {
		t.Fatalf("paths = %v", paths)
	}
	if _, ok := (*seen)[2].body["writers"].([]any); !ok {
		t.Fatalf("presence body = %v", (*seen)[2].body)
	}
	if !strings.Contains(out, "Saved achievements, stats, presence_writers") {
		t.Fatalf("out = %q", out)
	}
}

func TestProgressApplySaysWhatWasSavedAndWhichLoginIsNeeded(t *testing.T) {
	base, _ := settingsServer(t, func(n int, _ seenRequest) (int, string) {
		if n == 1 {
			return 200, `{"success":true,"data":{}}`
		}
		return 403, `{"success":false,"error":{"code":4073,"message":"This token's scopes don't cover this route"}}`
	})
	env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": base}
	_, err := runCLI(t, env, "progress", "apply", "--game", "g1", "--file", tempFile(t, "progress.yml", progressYML))
	if exitCode(err) != exitAPI {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	for _, want := range []string{"stats:", "Already saved: achievements", "mcp:catalog.write"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func refsCSV(n int) string {
	var b strings.Builder
	b.WriteString("id,name\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "item_%d,Item %d\n", i, i)
	}
	return b.String()
}

// refsReply keeps the service's rules: 500 a request, and every entry named.
func refsReply(saved map[string]bool, limit int) func(int, seenRequest) (int, string) {
	return func(_ int, r seenRequest) (int, string) {
		if r.method == http.MethodGet {
			return 200, fmt.Sprintf(`{"success":true,"data":{"usage":{"bytes_used":100,"bytes_limit":%d}}}`, limit)
		}
		refs, _ := r.body["references"].([]any)
		if len(refs) > 500 {
			return 400, `{"success":false,"error":{"code":4003,"message":"At most 500 references per sync request"}}`
		}
		if dry, _ := r.body["dry_run"].(bool); dry {
			return 200, fmt.Sprintf(`{"success":true,"data":{"dry_run":true,"projected_bytes":%d}}`, 100+len(refs)*10)
		}
		for _, v := range refs {
			saved[v.(map[string]any)["entity_id"].(string)] = true
		}
		return 200, `{"success":true,"data":{"ok":true}}`
	}
}

func TestAnalyticsSyncSends1200ReferencesFromEnvironmentSettings(t *testing.T) {
	saved := map[string]bool{}
	base, seen := settingsServer(t, refsReply(saved, 1<<20))
	env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": base, "BLAZIUM_GAME_UID": "g1"}
	out, err := runCLI(t, env, "analytics", "sync", "--in", tempFile(t, "items.csv", refsCSV(1200)))
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1200 || len(*seen) != 7 || !strings.Contains(out, "Synced 1200 references") {
		t.Fatalf("saved %d in %d requests: %s", len(saved), len(*seen), out)
	}
	if (*seen)[1].path != "/api/v1/private/games/g1/analytics/references" {
		t.Fatalf("path = %s", (*seen)[1].path)
	}
}

func TestAnalyticsSyncURLFlags(t *testing.T) {
	for _, flag := range []string{"--url", "--api-url"} {
		saved := map[string]bool{}
		base, _ := settingsServer(t, refsReply(saved, 1<<20))
		env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": "https://wrong.invalid", "BLAZIUM_GAME_UID": "wrong"}
		if _, err := runCLI(t, env, "analytics", "sync", "--game", "g1", flag, base, "--in", tempFile(t, "items.csv", refsCSV(2))); err != nil || len(saved) != 2 {
			t.Fatalf("%s: saved %d, err %v", flag, len(saved), err)
		}
	}
	env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": "http://api.example.com", "BLAZIUM_GAME_UID": "g1"}
	if _, err := runCLI(t, env, "analytics", "sync", "--in", tempFile(t, "items.csv", refsCSV(2))); exitCode(err) != exitUsage || err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("a token was allowed over plain http: %v", err)
	}
}

func TestAnalyticsSyncOverThePlanSavesNothing(t *testing.T) {
	saved := map[string]bool{}
	base, _ := settingsServer(t, refsReply(saved, 6000)) // Each request fits, all three do not.
	env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": base, "BLAZIUM_GAME_UID": "g1"}
	_, err := runCLI(t, env, "analytics", "sync", "--in", tempFile(t, "items.csv", refsCSV(1200)))
	if err == nil || !strings.Contains(err.Error(), "Nothing was saved") || len(saved) != 0 {
		t.Fatalf("saved %d, err %v", len(saved), err)
	}
}

func TestAnalyticsSyncRetriesOnlyWhatMayPass(t *testing.T) {
	file := tempFile(t, "items.csv", refsCSV(2))
	for status, want := range map[int]int{503: 2, 429: 2, 400: 1, 402: 1} {
		base, seen := settingsServer(t, func(n int, _ seenRequest) (int, string) {
			if n == 1 {
				return status, `{"success":false,"error":{"code":1,"message":"no"}}`
			}
			return 200, `{"success":true,"data":{"ok":true}}`
		})
		env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": base, "BLAZIUM_GAME_UID": "g1"}
		_, err := runCLI(t, env, "analytics", "sync", "--in", file)
		if len(*seen) != want || (want == 1) != (err != nil) {
			t.Errorf("status %d: %d requests, err %v", status, len(*seen), err)
		}
	}
}

func TestAccountRequestsHaveATimeLimit(t *testing.T) {
	cmd := deployCmd(t, map[string]string{"BLAZIUM_API_URL": "https://api.example.com"})
	t.Setenv("BLAZIUM_BEARER_TOKEN", "t")
	t.Setenv("BLAZIUM_GAME_UID", "g1")
	c, _, err := accountClient(cmd, "x", "y")
	if err != nil || c.httpClient.Timeout != accountRequestTimeout {
		t.Fatalf("client %+v, err %v", c, err)
	}
}

func TestRefListAndBatches(t *testing.T) {
	big := strings.Repeat("x", 4000)
	var list []any
	for i := 0; i < 450; i++ {
		list = append(list, map[string]any{"entity_type": "item", "entity_id": fmt.Sprint(i), "name": big})
	}
	list = append(list, map[string]any{"entity_type": "Item", "entity_id": "0", "name": "last"})
	refs, err := refList(list)
	if err != nil || len(refs) != 450 || !strings.Contains(string(refs[0]), `"last"`) {
		t.Fatalf("%d refs, %v", len(refs), err)
	}
	if n := len(refBatches(refs, maxRefBatchBytes)); n != 2 {
		t.Fatalf("%d batches", n)
	}
	sent := 0
	for _, b := range refBatches(refs, 5000) {
		sent += len(b)
	}
	if sent != 450 {
		t.Fatalf("batches hold %d entries", sent)
	}
	if _, err := refList([]any{"text"}); err == nil {
		t.Fatal("accepted a reference that is not an object")
	}
}

// An API key gets a 400 for any body over 8 KB.
func TestAnalyticsSyncWithAnAPIKeySendsSmallRequests(t *testing.T) {
	saved := map[string]bool{}
	inner := refsReply(saved, 1<<20)
	base, _ := settingsServer(t, func(n int, r seenRequest) (int, string) {
		if r.size > 8<<10 {
			return 400, `{"success":false,"error":{"code":4003,"message":"The game in this request could not be read"}}`
		}
		return inner(n, r)
	})
	env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": base, "BLAZIUM_GAME_UID": "g1"}
	if out, err := runCLI(t, env, "analytics", "sync", "--in", tempFile(t, "items.csv", refsCSV(1200))); err != nil || len(saved) != 1200 {
		t.Fatalf("saved %d, err %v: %s", len(saved), err, out)
	}
	long := "spec: progress\nstats:\n"
	for i := 0; i < 50; i++ {
		long += fmt.Sprintf("  - {slug: s%d, name: %s, op: max}\n", i, strings.Repeat("x", 200))
	}
	if _, err := runCLI(t, env, "progress", "apply", "--file", tempFile(t, "progress.yml", long)); err == nil || !strings.Contains(err.Error(), "8 KB") {
		t.Fatalf("err = %v", err)
	}
}

func TestSchemaNamesTakeTheAllowedForm(t *testing.T) {
	recs := []map[string]any{{"event": "LevelUp", "playerLevel": 3, "HTTP Code": 200, "ok_name": 1}, {"event": "Boss Fight!", "1st": true}, {"event": " levelup "}}
	schemas, changes, err := convertRecordsToSchemas(recs, false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range schemas {
		got = append(got, s.EventName)
		for _, f := range s.Fields {
			if !analyticsName.MatchString(f.Name) {
				t.Errorf("field %q", f.Name)
			}
			got = append(got, f.Name)
		}
	}
	// An event in the wrong case is only lowercased, as the service stores it.
	if want := "boss_fight n_1st levelup http_code ok_name player_level"; strings.Join(got, " ") != want {
		t.Fatalf("got %v", got)
	}
	if len(changes) != 6 {
		t.Fatalf("changes = %+v", changes)
	}
	for _, bad := range []map[string]any{
		{"event": "a", "playerLevel": 1, "player_level": 2},
		{"event": "a", "уровень": 1},
		{"event": "a", strings.Repeat("a", 65): 1},
	} {
		if _, _, err := convertRecordsToSchemas([]map[string]any{bad}, false); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestAnalyticsConvertPrintsEachChangeOffStdout(t *testing.T) {
	out, err := runCLI(t, nil, "analytics", "convert", "--mode", "schema", "--in", tempFile(t, "events.json", `[{"event":"a","playerLevel":1}]`))
	if err != nil || !strings.Contains(out, `Renamed field of a "playerLevel" to player_level`) {
		t.Fatalf("out %q, err %v", out, err)
	}
	if i := strings.Index(out, "Renamed"); !json.Valid([]byte(out[:i])) {
		t.Fatalf("stdout is not only the manifest: %q", out)
	}
}

func TestReadManifest(t *testing.T) {
	if _, ok, err := readManifest([]byte(`{"sword":{"name":"Sword"}}`)); ok || err != nil {
		t.Fatalf("data file: manifest %v, err %v", ok, err)
	}
	if _, ok, err := readManifest([]byte(`{"references":[]}`)); !ok || err != nil {
		t.Fatalf("manifest: %v, err %v", ok, err)
	}
	if _, _, err := readManifest([]byte(`{"schemas":null}`)); exitCode(err) != exitUsage || err == nil {
		t.Fatalf("a broken manifest would be converted: %v", err)
	}
}

func TestProgressApplyAfterALostAnswerDoesNotClaimNothingWasSaved(t *testing.T) {
	base, seen := settingsServer(t, func(int, seenRequest) (int, string) { return 503, `{"success":false}` })
	env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": base, "BLAZIUM_GAME_UID": "g1"}
	_, err := runCLI(t, env, "progress", "apply", "--file", tempFile(t, "progress.yml", progressYML))
	if err == nil || len(*seen) != 4 || !strings.Contains(err.Error(), "achievements may have been saved") {
		t.Fatalf("%d requests, err %v", len(*seen), err)
	}
}

func TestAnalyticsDryRunRetriesTheUsageRead(t *testing.T) {
	inner := refsReply(map[string]bool{}, 1<<20)
	base, _ := settingsServer(t, func(n int, r seenRequest) (int, string) {
		if n == 1 {
			return 503, `{"success":false}`
		}
		return inner(n, r)
	})
	env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": base, "BLAZIUM_GAME_UID": "g1"}
	if _, err := runCLI(t, env, "analytics", "sync", "--dry-run", "--in", tempFile(t, "items.csv", refsCSV(2))); err != nil {
		t.Fatal(err)
	}
}

// syncSchemaFile runs a schema sync against a server that answers the check
// with the given removed list, and returns the output and the real saves.
func syncSchemaFile(t *testing.T, file, removed string, extra ...string) (string, []seenRequest, error) {
	t.Helper()
	base, seen := settingsServer(t, func(int, seenRequest) (int, string) {
		return 200, `{"success":true,"data":{"added":["level_done"],"changed":[],"removed":` + removed + `,"count":1,"notes":["login_started is not used"]}}`
	})
	env := map[string]string{"BLAZIUM_BEARER_TOKEN": "t", "BLAZIUM_API_URL": base}
	out, err := runCLI(t, env, append([]string{"analytics", "sync", "--game", "g1", "--mode", "schema", "--in", tempFile(t, "events.json", file)}, extra...)...)
	var saves []seenRequest
	for _, r := range *seen {
		if r.body["dry_run"] != true {
			saves = append(saves, r)
		}
	}
	return out, saves, err
}

func TestSchemaSyncNeverSavesByAccident(t *testing.T) {
	for file, want := range map[string]string{
		`{"level_done":{"score":5}}`: `"level_done" has no event name`,
		`{}`:                         "no event",
		`[]`:                         "no events",
		`{"schemas":[]}`:             "is empty",
		`{"schemas":{"a":1}}`:        "not a list",
		`{"references":[{}]}`:        "holds references",
	} {
		if _, saves, err := syncSchemaFile(t, file, "[]"); err == nil || !strings.Contains(err.Error(), want) || len(saves) != 0 {
			t.Errorf("%s: saves %d, error %v", file, len(saves), err)
		}
	}
	const good = `{"event":"level_done","score":5}`
	if out, saves, err := syncSchemaFile(t, good, `["boss_down"]`); err == nil || !strings.Contains(err.Error(), "remove 1") || !strings.Contains(out, "Removed: boss_down") || len(saves) != 0 {
		t.Fatalf("a removal went through: saves %d, error %v, out %q", len(saves), err, out)
	}
	if _, saves, err := syncSchemaFile(t, good, "null"); err == nil || len(saves) != 0 {
		t.Fatalf("a server that lists nothing: saves %d, error %v", len(saves), err)
	}
	if out, saves, err := syncSchemaFile(t, good, `["boss_down"]`, "--dry-run"); err != nil || len(saves) != 0 || !strings.Contains(out, "Added: level_done") || !strings.Contains(out, "Note: login_started is not used") {
		t.Fatalf("a check: saves %d, error %v, out %q", len(saves), err, out)
	}
	for removed, extra := range map[string][]string{"[]": nil, `["boss_down"]`: {"--allow-remove"}} {
		_, saves, err := syncSchemaFile(t, good, removed, extra...)
		if err != nil || len(saves) != 1 || fmt.Sprint(saves[0].body["expect_removed"]) != strings.ReplaceAll(removed, `"`, "") {
			t.Fatalf("a sync that removes %s: saves %+v, error %v", removed, saves, err)
		}
	}
}
