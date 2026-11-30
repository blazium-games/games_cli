package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// Custom endpoints. A top-level .luau file in a pack is one route, named after the file. The ready-made features
// (daily, wheel, ...) are the same kind of file, but a file whose name is a feature id is also switched on and off
// by that feature, so a custom endpoint must not use one.

const (
	sapiDefaultCallURL = "https://sapi.blazium.online/v1"
	sapiKeyEnv         = "BLAZIUM_SAPI_KEY"
	sapiURLEnv         = "BLAZIUM_SAPI_URL"
	maxSapiCallBytes   = 1 << 20
)

var (
	sapiAuths      = []string{"anonymous", "user", "service", "signed"}
	sapiHTTPVerbs  = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	sapiRouteRe    = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
	cronFieldRe    = regexp.MustCompile(`^[0-9*/,\-]{1,64}$`)
	sapiActionRe   = regexp.MustCompile(`^[A-Za-z0-9_.\-]+(/[A-Za-z0-9_.\-]+)*$`)
	sapiIdemKeyRe  = regexp.MustCompile(`^[\x21-\x7e]{1,128}$`)
	sapiUserIDRe   = regexp.MustCompile(`^[\x21-\x7e]{1,64}$`)
	manifestAuthRe = regexp.MustCompile(`auth\s*=\s*"([a-z]+)"`)
	manifestCronRe = regexp.MustCompile(`cron\s*=\s*"([^"]+)"`)
	manifestVerbRe = regexp.MustCompile(`methods\s*=\s*\{([^}]*)\}`)
	manifestDescRe = regexp.MustCompile(`description\s*=\s*"([^"]*)"`)
)

// sapiFeatureID reports whether name is a feature or capability id.
func sapiFeatureID(name string) bool { return sapiKnownFeature(name) }

func checkLogicName(name string) error {
	switch {
	case !sapiRouteRe.MatchString(name):
		return usageErrorf("a logic name is 1-64 characters of a-z, 0-9, _ and - (it is the route and the file name)")
	case name == "lib":
		return usageErrorf("lib is the folder of shared helpers, not a logic name")
	case sapiFeatureID(name):
		return usageErrorf("%s is a feature id. A file with that name is switched on and off by the %s feature, so it is not a custom endpoint. "+
			"Use chauffeur sapi feature add %s for the feature, or pick another name", name, name, name)
	}
	return nil
}

func parseLogicMethods(raw string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		m := strings.ToUpper(strings.TrimSpace(part))
		if m == "" {
			continue
		}
		ok := false
		for _, v := range sapiHTTPVerbs {
			ok = ok || v == m
		}
		if !ok {
			return nil, usageErrorf("%q is not a method; use %s", part, strings.Join(sapiHTTPVerbs, ", "))
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil, usageErrorf("--methods needs at least one of %s", strings.Join(sapiHTTPVerbs, ", "))
	}
	return out, nil
}

func checkCron(expr string) error {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return usageErrorf("--schedule must be a five-field cron expression in UTC, such as \"0 0 * * *\"")
	}
	for _, f := range fields {
		if !cronFieldRe.MatchString(f) {
			return usageErrorf("--schedule field %q is not valid cron", f)
		}
	}
	return nil
}

func luaList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = `"` + s + `"`
	}
	return "{ " + strings.Join(q, ", ") + " }"
}

// sapiSignedSecret is the secret a signed endpoint of this name verifies with.
func sapiSignedSecret(name string) string { return strings.ReplaceAll(name, "-", "_") + "_hook" }

// sapiLogicSource is the starter file for a custom endpoint.
func sapiLogicSource(name, auth string, methods []string, cron string) string {
	var b strings.Builder
	if cron != "" {
		fmt.Fprintf(&b, "-- %s: a scheduled job. It runs on the schedule below, in UTC, on the stable channel.\n", name)
		b.WriteString("-- Free allows an interval of at least 1 hour, Grow 5 minutes, Scale 1 minute.\n")
		b.WriteString("-- Run it by hand with: chauffeur sapi schedules run " + name + "\n\n")
		b.WriteString("local guard = require(\"lib.guard\")\n\n")
		b.WriteString("return {\n    auth = \"service\",\n    methods = { \"POST\" },\n")
		fmt.Fprintf(&b, "    schedule = { cron = %q },\n", cron)
		fmt.Fprintf(&b, "    description = \"Scheduled job %s.\",\n", name)
		b.WriteString("    handler = function(req)\n        local denied = guard.server(req)\n        if denied then\n            return denied\n        end\n")
		fmt.Fprintf(&b, "        log.info(\"%s ran\", { caller = req.caller })\n", name)
		b.WriteString("        return { ok = true, data = { ran = true }, server_time = std.time.now() }\n    end,\n}\n")
		return b.String()
	}
	fmt.Fprintf(&b, "-- %s: a custom endpoint. The file name is the route.\n--\n", name)
	for _, m := range methods {
		fmt.Fprintf(&b, "--   %-6s /v1/{game_uid}/%s[/<action>]\n", m, name)
	}
	b.WriteString("--\n-- Add actions as actions[\"<METHOD>:<action>\"]; an empty action is the bare route. Do not name a file after a\n")
	b.WriteString("-- feature (daily, wheel, ...): a file with a feature's name is switched by that feature.\n")
	b.WriteString("-- Declare what the script touches in the manifest: uses = { ... }, data = { read = ..., write = ... }.\n")
	b.WriteString("local router = require(\"lib.router\")\n\nlocal actions = {}\n")
	for _, m := range methods {
		fmt.Fprintf(&b, "\nactions[\"%s:\"] = function(req)\n", m)
		if m == "GET" || m == "DELETE" {
			fmt.Fprintf(&b, "    return router.ok({ logic = \"%s\", method = req.method, channel = req.channel })\n", name)
		} else {
			fmt.Fprintf(&b, "    return router.ok({ logic = \"%s\", method = req.method, received = req.body })\n", name)
		}
		b.WriteString("end\n")
	}
	b.WriteString("\nreturn {\n")
	fmt.Fprintf(&b, "    auth = %q,\n    methods = %s,\n", auth, luaList(methods))
	if auth == "signed" {
		fmt.Fprintf(&b, "    signed = { secret = %q },\n", sapiSignedSecret(name))
	}
	fmt.Fprintf(&b, "    description = \"Custom endpoint %s.\",\n    handler = router.dispatch(actions),\n}\n", name)
	return b.String()
}

// sapiLogicTest is the starter test: every method answers, an unknown action is a 404.
func sapiLogicTest(name, auth string, methods []string, cron string) string {
	var b strings.Builder
	if cron != "" {
		fmt.Fprintf(&b, "return {\n    runs_for_the_schedule = function()\n        local r = t.call(%q, { service = true })\n        t.eq(r.status, 200)\n        t.eq(r.body.ok, true)\n    end,\n\n", name)
		fmt.Fprintf(&b, "    refuses_players = function()\n        local r = t.call(%q, { user = \"ada\" })\n        t.eq(r.status, 403)\n    end,\n}\n", name)
		return b.String()
	}
	who := "user = \"ada\", "
	switch auth {
	case "anonymous":
		who = ""
	case "service", "signed":
		who = "service = true, "
	}
	b.WriteString("return {\n")
	for _, m := range methods {
		fmt.Fprintf(&b, "    answers_%s = function()\n        local r = t.call(%q, { %smethod = %q, body = {} })\n        t.eq(r.status, 200)\n        t.eq(r.body.ok, true)\n    end,\n\n",
			strings.ToLower(m), name, who, m)
	}
	fmt.Fprintf(&b, "    unknown_action_is_404 = function()\n        local r = t.call(%q, { %smethod = %q })\n        t.eq(r.status, 404)\n    end,\n}\n", name+"/nope", who, methods[0])
	return b.String()
}

type logicOpts struct {
	Dir     string
	Auth    string
	Methods []string
	Cron    string
	Force   bool
}

// sapiAddLogic writes <name>.luau and <name>.test.luau, plus the lib/ helpers if the pack has none.
func sapiAddLogic(name string, o logicOpts) (written, skipped []string, err error) {
	if err := checkLogicName(name); err != nil {
		return nil, nil, err
	}
	if o.Cron != "" {
		if err := checkCron(o.Cron); err != nil {
			return nil, nil, err
		}
		if o.Auth != "service" {
			return nil, nil, usageErrorf("a scheduled endpoint runs as the schedule, so its auth is service (drop --auth, or use --auth service)")
		}
		if len(o.Methods) != 1 || o.Methods[0] != "POST" {
			return nil, nil, usageErrorf("a scheduled endpoint is a POST (drop --methods)")
		}
	}
	if o.Auth == "signed" && len(sapiSignedSecret(name)) > 64 {
		return nil, nil, usageErrorf("a signed endpoint names the secret %s, which is over 64 characters; use a shorter name", sapiSignedSecret(name))
	}
	if strings.TrimSpace(o.Dir) == "" {
		return nil, nil, usageErrorf("--dir is required")
	}
	files := map[string]string{
		name + ".luau":      sapiLogicSource(name, o.Auth, o.Methods, o.Cron),
		name + ".test.luau": sapiLogicTest(name, o.Auth, o.Methods, o.Cron),
	}
	out, err := openBeneathDir(o.Dir)
	if err != nil {
		return nil, nil, err
	}
	defer out.Close()
	names := []string{name + ".luau", name + ".test.luau"}
	for _, rel := range names {
		exists, lerr := out.Lexists(rel)
		if lerr != nil {
			return nil, nil, lerr
		}
		if exists && !o.Force {
			return nil, nil, usageErrorf("%s already exists in %s (--force overwrites it)", rel, o.Dir)
		}
	}
	lib, _, err := sapiScaffold(o.Dir, nil, false)
	if err != nil {
		return nil, nil, err
	}
	written = append(written, lib...)
	for _, rel := range names {
		if err := out.WriteFile(rel, []byte(files[rel]), 0o644); err != nil {
			return written, nil, err
		}
		written = append(written, rel)
	}
	return written, skipped, nil
}

var sapiLogicCmd = &cobra.Command{
	Use:   "logic",
	Short: "Add and list custom endpoints in a Scripted API pack",
}

var sapiLogicAddCmd = &cobra.Command{
	Use:   "add <name>",
	Short: "Create a custom endpoint and its test in the pack",
	Long: `Create <name>.luau and <name>.test.luau in the pack: one custom route at
/v1/{game_uid}/<name>, written with the shared router so you can add actions.
The lib/ helpers are copied in if the pack has none. Nothing is uploaded; run
chauffeur sapi test, then chauffeur sapi publish.

A custom endpoint is switched on by the Scripted API itself. It must not be
named after a feature (daily, wheel, ...): the file of a feature is switched on
and off by that feature. Use chauffeur sapi feature add for those.

  --auth       anonymous, user (default), service or signed
  --methods    comma separated: GET, POST, PUT, PATCH, DELETE (default GET,POST)
  --schedule   a five-field UTC cron expression: the endpoint becomes a scheduled
               job (auth service, POST)

A signed endpoint names the secret <name>_hook (a - in the name becomes _); store
it with chauffeur sapi secret set <name>_hook.`,
	Example: `  chauffeur sapi logic add craft --dir sapi
  chauffeur sapi logic add webhook --auth signed --methods POST --dir sapi
  chauffeur sapi logic add nightly_cleanup --schedule "0 3 * * *" --dir sapi`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := strings.ToLower(strings.TrimSpace(args[0]))
		dir, _ := cmd.Flags().GetString("dir")
		auth, _ := cmd.Flags().GetString("auth")
		rawMethods, _ := cmd.Flags().GetString("methods")
		cron, _ := cmd.Flags().GetString("schedule")
		force, _ := cmd.Flags().GetBool("force")
		cron = strings.TrimSpace(cron)
		auth = strings.ToLower(strings.TrimSpace(auth))
		valid := false
		for _, a := range sapiAuths {
			valid = valid || a == auth
		}
		if !valid {
			return usageErrorf("--auth must be one of %s", strings.Join(sapiAuths, ", "))
		}
		methods, err := parseLogicMethods(rawMethods)
		if err != nil {
			return err
		}
		if cron != "" {
			if !cmd.Flags().Changed("auth") {
				auth = "service"
			}
			if !cmd.Flags().Changed("methods") {
				methods = []string{"POST"}
			}
		}
		written, skipped, err := sapiAddLogic(name, logicOpts{Dir: dir, Auth: auth, Methods: methods, Cron: cron, Force: force})
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "dir": dir, "logic": name, "auth": auth, "methods": methods, "schedule": cron, "written": written, "skipped": skipped})
		}
		for _, f := range written {
			logf("  wrote %s\n", f)
		}
		logf("Next: chauffeur sapi test --dir %s, then chauffeur sapi publish --dir %s --channel <name>. Call it with: chauffeur sapi call %s\n", dir, dir, name)
		if auth == "signed" {
			logf("Store its signing secret: chauffeur sapi secret set %s\n", sapiSignedSecret(name))
		}
		return nil
	},
}

// logicInfo describes one top-level logic file.
type logicInfo struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"` // custom, feature or scheduled
	Feature     string   `json:"feature,omitempty"`
	Auth        string   `json:"auth,omitempty"`
	Methods     []string `json:"methods,omitempty"`
	Schedule    string   `json:"schedule,omitempty"`
	Description string   `json:"description,omitempty"`
	Test        bool     `json:"test"`
	File        string   `json:"file"`
}

// scanLogics reads the manifests of the pack's top-level logic files as text. Nothing is run.
func scanLogics(files []lobbyFile) []logicInfo {
	tests := map[string]bool{}
	for _, f := range files {
		if !strings.Contains(f.name, "/") && strings.Contains(f.name, ".test.") {
			tests[strings.SplitN(f.name, ".test.", 2)[0]] = true
		}
	}
	var out []logicInfo
	for _, f := range files {
		if strings.Contains(f.name, "/") || strings.Contains(f.name, `\`) || strings.Contains(f.name, ".test.") || f.name == lobbyManifest {
			continue
		}
		name := strings.TrimSuffix(strings.TrimSuffix(f.name, ".luau"), ".lua")
		if name == f.name {
			continue
		}
		src := string(f.body)
		if len(src) > 64<<10 {
			src = src[:64<<10]
		}
		li := logicInfo{Name: name, Kind: "custom", File: f.name, Test: tests[name]}
		if m := manifestAuthRe.FindStringSubmatch(src); m != nil {
			li.Auth = m[1]
		}
		if m := manifestCronRe.FindStringSubmatch(src); m != nil {
			li.Schedule, li.Kind = m[1], "scheduled"
		}
		if m := manifestVerbRe.FindStringSubmatch(src); m != nil {
			for _, v := range regexp.MustCompile(`"([A-Za-z]+)"`).FindAllStringSubmatch(m[1], -1) {
				li.Methods = append(li.Methods, strings.ToUpper(v[1]))
			}
		}
		if m := manifestDescRe.FindStringSubmatch(src); m != nil {
			li.Description = m[1]
		}
		if sapiHasStarter(name) {
			li.Kind, li.Feature = "feature", name
		}
		out = append(out, li)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var sapiLogicsCmd = &cobra.Command{
	Use:   "logics",
	Short: "List the logic files in a pack: custom endpoints, features and schedules",
	Long: `List the top-level logic files of a pack with their auth, methods and schedule,
read from the manifest as text (nothing is run). A file named after a feature
(daily, wheel, ...) is marked as that feature: it is switched on and off by the
feature, not by the Scripted API as a whole.`,
	Example: "  chauffeur sapi logics\n  chauffeur sapi logics --dir sapi --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, _ := cmd.Flags().GetString("dir")
		files, err := lobbyLuaFiles(dir)
		if err != nil {
			return err
		}
		logics := scanLogics(files)
		if jsonOutput {
			if logics == nil {
				logics = []logicInfo{}
			}
			return emit(map[string]any{"ok": true, "dir": dir, "logics": logics})
		}
		if len(logics) == 0 {
			logln("No logic files in " + dir + ".")
			return nil
		}
		for _, l := range logics {
			extra := ""
			switch l.Kind {
			case "feature":
				extra = "  gated by the " + l.Feature + " feature"
			case "scheduled":
				extra = "  cron " + l.Schedule
			}
			test := "no test"
			if l.Test {
				test = "tested"
			}
			logf("%-24s %-9s auth=%-9s %s  %s%s\n", l.Name, l.Kind, orDash(l.Auth), strings.Join(l.Methods, ","), test, extra)
		}
		return nil
	},
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// featureNamedFileNotes says which top-level files take a feature's name but are not that feature's starter script.
// Such a file is switched on and off by the feature, which is rarely what a custom endpoint wants.
func featureNamedFileNotes(files []lobbyFile) []string {
	var notes []string
	for _, f := range files {
		if strings.Contains(f.name, "/") || strings.Contains(f.name, `\`) || strings.Contains(f.name, ".test.") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(f.name), ".luau"), ".lua")
		if !sapiHasStarter(id) || id == f.name {
			continue
		}
		starter, err := sapiTemplateFS.ReadFile(path.Join(sapiTemplateRoot, id+".luau"))
		if err == nil && bytes.Equal(bytes.TrimSpace(starter), bytes.TrimSpace(f.body)) {
			continue
		}
		notes = append(notes, fmt.Sprintf("Note: %s is named like the %s feature, so it runs only while the game owner has the %s feature on. "+
			"That is right for a customised %s. A custom endpoint should have another name.", f.name, id, id, id))
	}
	sort.Strings(notes)
	return notes
}

func noteFeatureNamedFiles(dir string) {
	files, err := lobbyLuaFiles(dir)
	if err != nil {
		return
	}
	for _, n := range featureNamedFileNotes(files) {
		fmt.Fprintln(stderr, termText(n))
	}
}

// ---- sapi call ----

func callLogicPath(arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	rawPath, rawQuery, _ := strings.Cut(arg, "?")
	rawPath = strings.Trim(rawPath, "/")
	logic, action, _ := strings.Cut(rawPath, "/")
	if !sapiRouteRe.MatchString(logic) {
		return "", usageErrorf("the logic name must be 1-64 characters of a-z, 0-9, _ and -, optionally followed by /action")
	}
	if action != "" && (!sapiActionRe.MatchString(action) || strings.Contains(action, "..")) {
		return "", usageErrorf("the action may contain letters, digits, _ . - and / only")
	}
	if len(rawPath) > 256 {
		return "", usageErrorf("the path is too long")
	}
	p := logic
	if action != "" {
		p += "/" + action
	}
	if rawQuery != "" {
		if _, err := url.ParseQuery(rawQuery); err != nil {
			return "", usageErrorf("the query string is not valid")
		}
		p += "?" + rawQuery
	}
	return p, nil
}

func sapiKeyFrom(cmd *cobra.Command) (string, error) {
	if fromStdin, _ := cmd.Flags().GetBool("sapi-key-stdin"); fromStdin {
		if deployStdin, _ := cmd.Flags().GetBool("secret-stdin"); deployStdin {
			return "", usageErrorf("--sapi-key-stdin and --secret-stdin both read stdin; use one of them and set the other key in its environment variable")
		}
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", fmt.Errorf("failed to read the server key from stdin: %w", err)
		}
		key := strings.TrimSpace(line)
		if key == "" {
			return "", usageErrorf("the server key on stdin is empty")
		}
		return key, nil
	}
	key := strings.TrimSpace(os.Getenv(sapiKeyEnv))
	if key == "" {
		return "", usageErrorf("a game server key is needed: set %s, or pipe it with --sapi-key-stdin. It is not accepted as a flag value, so it stays out of shell history and the process list", sapiKeyEnv)
	}
	return key, nil
}

func sapiCallBase() (string, error) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv(sapiURLEnv)), "/")
	if base == "" {
		base = sapiDefaultCallURL
	}
	if err := checkServiceURL(base); err != nil {
		return "", err
	}
	return base, nil
}

// sapiCall sends one request to the Scripted API with a server key and returns the status and body.
func sapiCall(base, game, logicPath, method, key, user, channel, idem string, body []byte, timeout time.Duration) (int, []byte, error) {
	target := base + "/" + url.PathEscape(game) + "/" + logicPath
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, target, rdr)
	if err != nil {
		return 0, nil, usageErrorf("invalid request: %v", err)
	}
	req.Header.Set("X-Sapi-Key", key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "chauffeur/"+version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.Header.Set("X-Sapi-User", user)
	}
	if channel != "" {
		req.Header.Set("X-Blazium-Channel", channel)
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	hc := newHTTPClient()
	hc.Timeout = timeout
	// The server key must never follow a redirect to another host, so no redirect is followed at all.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, &networkError{err: scrubError(err, key)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSapiCallBytes+1))
	if err != nil {
		return 0, nil, &networkError{err: scrubError(err, key)}
	}
	if len(raw) > maxSapiCallBytes {
		return resp.StatusCode, nil, &apiError{Status: resp.StatusCode, Message: "the response is larger than 1 MiB"}
	}
	return resp.StatusCode, raw, nil
}

var sapiCallCmd = &cobra.Command{
	Use:   "call <logic>[/action][?query]",
	Short: "Call a Scripted API endpoint with a game server key",
	Long: `Send one request to the game's live Scripted API as a game server (the service
caller), for smoke tests and automation. The answer is printed; with --json it
is one object with the status and the parsed body. A 4xx or 5xx answer exits 2,
a network failure exits 3.

The server key is read from ` + sapiKeyEnv + ` or, with --sapi-key-stdin, from the first line of
stdin. It is never accepted as a flag value, never printed, and sent only to
the Scripted API host. Redirects are not followed.

The game is the one that owns the deploy key (BLAZIUM_ACCESS_TOKEN and
BLAZIUM_SECRET_KEY); pass --game <uid> to skip that lookup and use no deploy
key. The base URL is ` + sapiDefaultCallURL + `; ` + sapiURLEnv + ` overrides it (https, or
localhost for a local server).

  --user      acts for this player id (X-Sapi-User; a service call otherwise)
  --channel   release channel to call (default stable)

Without --method the call is a GET, or a POST when it has a body. Use
--idempotency-key on POSTs a retry might repeat.`,
	Example: `  chauffeur sapi call craft
  chauffeur sapi call daily/status --user player-42 --channel beta
  chauffeur sapi call craft/make --body '{"item":"sword"}' --idempotency-key craft-42-1 --json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		fl := cmd.Flags()
		logicPath, err := callLogicPath(args[0])
		if err != nil {
			return err
		}
		method, _ := fl.GetString("method")
		bodyStr, _ := fl.GetString("body")
		bodyFile, _ := fl.GetString("body-file")
		channel, _ := fl.GetString("channel")
		game, _ := fl.GetString("game")
		user, _ := fl.GetString("user")
		idem, _ := fl.GetString("idempotency-key")
		timeout, _ := fl.GetDuration("timeout")

		var body []byte
		switch {
		case bodyStr != "" && bodyFile != "":
			return usageErrorf("use --body or --body-file, not both")
		case bodyStr != "":
			body = []byte(bodyStr)
		case bodyFile != "":
			f, err := os.Open(bodyFile)
			if err != nil {
				return usageErrorf("cannot read %s: %v", bodyFile, err)
			}
			body, err = io.ReadAll(io.LimitReader(f, maxSapiCallBytes+1))
			f.Close()
			if err != nil {
				return err
			}
		}
		if len(body) > maxSapiCallBytes {
			return usageErrorf("the body is larger than 1 MiB")
		}
		if body != nil && !json.Valid(body) {
			return usageErrorf("the body must be valid JSON")
		}
		method = strings.ToUpper(strings.TrimSpace(method))
		if method == "" {
			method = "GET"
			if body != nil {
				method = "POST"
			}
		}
		ok := false
		for _, v := range sapiHTTPVerbs {
			ok = ok || v == method
		}
		if !ok {
			return usageErrorf("--method must be one of %s", strings.Join(sapiHTTPVerbs, ", "))
		}
		if (method == "GET" || method == "DELETE") && body != nil {
			return usageErrorf("a %s request has no body", method)
		}
		if channel != "" && !sapiChannelRe.MatchString(channel) {
			return usageErrorf("--channel must be 1-32 lowercase letters, digits, - or _")
		}
		if user != "" && !sapiUserIDRe.MatchString(user) {
			return usageErrorf("--user must be 1-64 printable characters")
		}
		if idem != "" && !sapiIdemKeyRe.MatchString(idem) {
			return usageErrorf("--idempotency-key must be 1-128 printable characters")
		}
		if timeout < time.Second || timeout > 5*time.Minute {
			return usageErrorf("--timeout must be between 1s and 5m")
		}
		base, err := sapiCallBase()
		if err != nil {
			return err
		}
		key, err := sapiKeyFrom(cmd)
		if err != nil {
			return err
		}
		if game == "" {
			c, err := deployClient(cmd)
			if err != nil {
				return err
			}
			resp, err := c.GetJSON("/tool/info")
			if err != nil {
				return err
			}
			game = str(resp.Data["game_uid"])
		}
		if !validUID(game) {
			return usageErrorf("--game must be a game uid")
		}
		status, raw, err := sapiCall(base, game, logicPath, method, key, user, channel, idem, body, timeout)
		if err != nil {
			return err
		}
		var parsed any
		if json.Unmarshal(raw, &parsed) != nil {
			parsed = string(raw)
		}
		if status >= 400 {
			return sapiAnswerError(status, parsed)
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "status": status, "body": parsed})
		}
		if s, isText := parsed.(string); isText {
			_, err = fmt.Fprintln(stdout, termText(s))
			return err
		}
		pretty, _ := json.MarshalIndent(parsed, "", "  ")
		_, err = fmt.Fprintln(stdout, termText(string(pretty)))
		return err
	},
}

// sapiAnswerError turns a 4xx or 5xx answer into an *apiError (exit 2) that carries the logic's error key and message.
func sapiAnswerError(status int, body any) error {
	ae := &apiError{Status: status, Message: http.StatusText(status)}
	if m, ok := body.(map[string]any); ok {
		if e, ok := m["error"].(map[string]any); ok {
			key, msg := str(e["key"]), str(e["message"])
			switch {
			case key != "" && msg != "":
				ae.Message = key + ": " + msg
			case msg != "":
				ae.Message = msg
			case key != "":
				ae.Message = key
			}
			ae.Code = int(int64Of(e["code"]))
			if d, ok := e["data"].(map[string]any); ok {
				ae.Data = d
			}
		}
	}
	return ae
}

func init() {
	sapiLogicAddCmd.Flags().String("dir", ".", "Directory of the pack")
	sapiLogicAddCmd.Flags().String("auth", "user", "Who may call it: anonymous, user, service or signed")
	sapiLogicAddCmd.Flags().String("methods", "GET,POST", "Comma separated HTTP methods: GET, POST, PUT, PATCH, DELETE")
	sapiLogicAddCmd.Flags().String("schedule", "", "Make it a scheduled job: a five-field UTC cron expression such as \"0 3 * * *\"")
	sapiLogicAddCmd.Flags().Bool("force", false, "Overwrite files that already exist")
	sapiLogicCmd.AddCommand(sapiLogicAddCmd)

	sapiLogicsCmd.Flags().String("dir", ".", "Directory of the pack")

	f := sapiCallCmd.Flags()
	f.String("method", "", "HTTP method: GET, POST, PUT, PATCH or DELETE (default GET, or POST with a body)")
	f.String("body", "", "JSON request body")
	f.String("body-file", "", "Read the JSON request body from this file (at most 1 MiB)")
	f.String("channel", "", "Release channel to call (default stable)")
	f.String("game", "", "Game uid to call; skips the deploy key lookup")
	f.String("user", "", "Act for this player id (X-Sapi-User)")
	f.String("idempotency-key", "", "Idempotency-Key header: a retry with the same key replays the first answer for 24 hours")
	f.Duration("timeout", 30*time.Second, "Give up after this long (1s to 5m)")
	f.Bool("sapi-key-stdin", false, "Read the game server key from the first line of stdin instead of "+sapiKeyEnv)

	sapiCmd.AddCommand(sapiLogicCmd, sapiLogicsCmd, sapiCallCmd)
}
