package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// Crash reports are read with the game's deploy key, the same key that uploads
// builds. The key reads this game's crashes only, inside the plan's retention
// window (reports older than that are purged).

var crashIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const crashAuthNote = `Authenticates with the game's deploy key: BLAZIUM_ACCESS_TOKEN and
BLAZIUM_SECRET_KEY (or --secret-stdin). The key reads this game's crashes only,
inside the plan's retention window.`

// maxStackBytes caps a stackwalk read into memory.
const maxStackBytes = 64 << 20

func canonicalCrashID(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !crashIDRe.MatchString(s) {
		return "", usageErrorf("crash id must be 1-64 letters, digits, - or _ (see chauffeur crashes)")
	}
	return s, nil
}

// parseSince reads --since: a duration such as 90m, 24h or 7d, or an RFC 3339 time.
func parseSince(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	d, err := parseLongDuration(raw)
	if err != nil || d <= 0 {
		return time.Time{}, usageErrorf("--since must be a duration such as 24h or 7d, or an RFC 3339 time such as 2026-11-30T00:00:00Z")
	}
	return now.Add(-d).UTC(), nil
}

func parseLongDuration(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseFloat(days, 64)
		if err != nil || n < 0 || n > 3650 {
			return 0, fmt.Errorf("bad duration")
		}
		return time.Duration(n * float64(24*time.Hour)), nil
	}
	return time.ParseDuration(s)
}

// friendlyCrashError says what an error from the crash routes usually means.
func friendlyCrashError(err error) error {
	ae, ok := err.(*apiError)
	if !ok {
		return err
	}
	out := *ae
	switch {
	case ae.Status == http.StatusNotFound && ae.Code == 0:
		out.Message = "this Blazium service does not have the crash routes yet; try again after the next deploy"
	case ae.Status == http.StatusNotFound && ae.Code == 4040:
		out.Message = "crash not found: the id may be wrong, outside this plan's retention window, or already purged"
	case ae.Status == http.StatusConflict && ae.Code == 4090:
		out.Message = ae.Message + " (the game has not uploaded it yet; try again later)"
	}
	return &out
}

type crashFilter struct {
	Group   string
	Build   string
	Since   time.Time
	Code    string
	Install string
	Scene   string
	Country string
}

func (f crashFilter) query(limit int, cursor string) string {
	q := url.Values{}
	if f.Group != "" {
		q.Set("group", f.Group)
	}
	if f.Build != "" {
		q.Set("build_id", f.Build)
	}
	for name, value := range map[string]string{"code": f.Code, "same_install_as": f.Install, "scene": f.Scene, "country": f.Country} {
		if value != "" {
			q.Set(name, value)
		}
	}
	if !f.Since.IsZero() {
		q.Set("since", f.Since.UTC().Format(time.RFC3339))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if cursor != "" {
		q.Set("next", cursor)
	}
	return q.Encode()
}

func crashFilterFrom(cmd *cobra.Command) (crashFilter, error) {
	var f crashFilter
	f.Group, _ = cmd.Flags().GetString("group")
	f.Build, _ = cmd.Flags().GetString("build-id")
	for name, value := range map[string]*string{"code": &f.Code, "same-install-as": &f.Install, "scene": &f.Scene, "country": &f.Country} {
		text, _ := cmd.Flags().GetString(name)
		*value = strings.TrimSpace(text)
	}
	f.Group = strings.TrimSpace(f.Group)
	f.Build = strings.TrimSpace(f.Build)
	if len(f.Build) > 64 {
		return f, usageErrorf("--build-id is too long")
	}
	since, _ := cmd.Flags().GetString("since")
	var err error
	f.Since, err = parseSince(since, time.Now())
	return f, err
}

// listCrashes reads one page, or every page with all. limit caps the rows
// returned (0 is no cap). next is the cursor of the following page, if any.
func listCrashes(c *Client, f crashFilter, pageSize int, cursor string, all bool, limit int) (rows []map[string]any, next string, err error) {
	for pages := 0; ; pages++ {
		size := pageSize
		if limit > 0 && limit-len(rows) < size {
			size = limit - len(rows)
		}
		resp, err := c.GetJSON("/tool/crashes?" + f.query(size, cursor))
		if err != nil {
			return nil, "", friendlyCrashError(err)
		}
		items, _ := resp.Data["crashes"].([]any)
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				rows = append(rows, m)
			}
		}
		next = str(resp.Data["next"])
		if !all || next == "" || (limit > 0 && len(rows) >= limit) {
			return rows, next, nil
		}
		if pages >= 1000 {
			return rows, next, fmt.Errorf("stopped after 1000 pages of crashes; narrow it with --since")
		}
		cursor = next
	}
}

func crashFlags(cmd *cobra.Command) {
	cmd.Flags().String("group", "", "Only crashes in this crash group id (see chauffeur crashes groups)")
	cmd.Flags().String("build-id", "", "Only crashes from this build id")
	cmd.Flags().String("code", "", "Only the crash with this support code, such as 3F9A-01BC, or this crash id")
	cmd.Flags().String("same-install-as", "", "Only crashes from the installation that sent this crash id")
	cmd.Flags().String("scene", "", "Only crashes in this scene")
	cmd.Flags().String("country", "", "Only crashes from this country, such as DE")
	cmd.Flags().String("since", "", "Only crashes newer than this: a duration such as 24h or 7d, or an RFC 3339 time")
}

var crashesCmd = &cobra.Command{
	Use:   "crashes",
	Short: "Test crash reporting or read reports for a game",
	Long: `Use chauffeur crashes test with the public app and build IDs to check setup.

List the crash reports filed for the game this deploy key belongs to, and save
their dumps, logs and stack traces for local debugging or CI.

Crash reports are kept for the plan's retention window; older ones are purged.
Dumps are raw minidumps that can hold memory from a player's machine, so keep
them private. Opening them in a debugger is up to you.

Pull what is new since a time with: chauffeur crashes pull --since 24h --dir ./crashes

` + crashAuthNote,
	Example: `  chauffeur crashes
  chauffeur crashes --build-id 8d1f... --since 7d --all
  chauffeur crashes pull --since 24h --dir ./crashes`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := crashFilterFrom(cmd)
		if err != nil {
			return err
		}
		limit, _ := cmd.Flags().GetInt("limit")
		all, _ := cmd.Flags().GetBool("all")
		cursor, _ := cmd.Flags().GetString("cursor")
		if limit < 1 || limit > 100000 {
			return usageErrorf("--limit must be 1-100000")
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		pageSize := min(limit, 100)
		rows, next, err := listCrashes(c, f, pageSize, strings.TrimSpace(cursor), all, limit)
		if err != nil {
			return err
		}
		if jsonOutput {
			out := map[string]any{"ok": true, "crashes": rows, "count": len(rows)}
			if next != "" {
				out["next"] = next
			}
			return emit(out)
		}
		if len(rows) == 0 {
			logln("No crash reports.")
			return nil
		}
		for _, r := range rows {
			scene := ""
			if name := str(r["scene"]); name != "" {
				scene = "  scene=" + name
			}
			logf("%s  %s  build=%s  %s/%s  group=%s  %s%s\n", str(r["id"]), str(r["timestamp"]), str(r["build_id"]),
				str(r["os"]), str(r["arch"]), str(r["group_id"]), crashFileFlags(r), scene)
		}
		if next != "" {
			logf("More: --cursor %s\n", next)
		}
		return nil
	},
}

func crashFileFlags(r map[string]any) string {
	var have []string
	for _, k := range []string{"dump", "log", "stack"} {
		if b, _ := r["has_"+k].(bool); b {
			have = append(have, k)
		}
	}
	if len(have) == 0 {
		return "no files"
	}
	return strings.Join(have, "+")
}

var crashGroupsCmd = &cobra.Command{
	Use:   "groups",
	Short: "List crash groups (crashes that share a signature)",
	Long: `List crash groups: crashes that share a signature, with how many reports each
has, how many installations they came from, and when it was last seen. An
installation counts only if the player agreed to launch health.

--search looks in the title and the top lines of the stack.

` + crashAuthNote,
	Example: "  chauffeur crashes groups --search save --sort installs\n  chauffeur crashes groups --sort count --status regressed --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		path, err := crashGroupPath(cmd)
		if err != nil {
			return err
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := c.GetJSON(path)
		if err != nil {
			return friendlyCrashError(err)
		}
		groups, _ := resp.Data["groups"].([]any)
		if resp.Data == nil {
			return fmt.Errorf("the service did not return a crash group page")
		}
		if jsonOutput {
			resp.Data["ok"] = true
			return emit(resp.Data)
		}
		if len(groups) == 0 {
			logln("No crash groups.")
			return nil
		}
		for _, g := range groups {
			m, _ := g.(map[string]any)
			installs := ""
			if n, ok := m["installs"].(float64); ok && n > 0 {
				installs = fmt.Sprintf("  installs=%.0f", n)
			}
			logf("%s  %s  count=%s%s  last=%s  status=%s  sample=%s\n", str(m["uid"]), str(m["title"]), str(m["count"]), installs, str(m["last_seen"]), str(m["status"]), str(m["sample_crash_id"]))
		}
		if next := str(resp.Data["next_page"]); next != "" {
			logf("More: --page %s\n", next)
		}
		return nil
	},
}

var crashSummaryID = regexp.MustCompile(`^[A-Za-z0-9_+-]{1,80}$`)

// Keep the same allowlist as get_crash(summary_only=true) in games_mcp.
// Never pass through free text, nested metadata or new service fields.
func crashSummary(report map[string]any, id string) (map[string]any, error) {
	if report["id"] != id {
		return nil, fmt.Errorf("the service did not return the requested crash")
	}
	summary := map[string]any{"id": id, "summary_only": true}
	for _, key := range []string{"app_id", "build_id", "group_id"} {
		if v, ok := report[key].(string); ok && crashSummaryID.MatchString(v) {
			summary[key] = v
		}
	}
	for _, key := range []string{"unregistered", "has_dump", "has_log", "has_stack", "symbolicated", "engine_symbols"} {
		if flag, ok := report[key].(bool); ok {
			summary[key] = flag
		}
	}
	if modules, ok := report["missing_modules"].([]any); ok {
		summary["missing_module_count"] = len(modules)
	}
	return summary, nil
}

var crashInstallsCmd = &cobra.Command{
	Use:   "installs <group-id>",
	Short: "List the installations that a crash group affects",
	Long: `List the installations behind one crash group, the newest first: how many
reports each sent, its version, system, graphics card and country.

An installation is one copy of the game on one computer. It has no name and no
id here, and it counts only if the player agreed to launch health. To list every
report of one, use chauffeur crashes --same-install-as with its newest report.

` + crashAuthNote,
	Example: "  chauffeur crashes installs 5f0c1e7a-0000-4000-8000-000000000000\n  chauffeur crashes installs 5f0c1e7a-0000-4000-8000-000000000000 --page 2 --json",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := canonicalCrashID(args[0])
		if err != nil {
			return err
		}
		page, _ := cmd.Flags().GetInt("page")
		if page < 1 {
			return usageErrorf("--page starts at 1")
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := c.GetJSON("/tool/crash-groups/" + url.PathEscape(id) + "/installs?limit=100&page=" + strconv.Itoa(page))
		if err != nil {
			return friendlyCrashError(err)
		}
		if jsonOutput {
			out := map[string]any{"ok": true}
			for k, v := range resp.Data {
				out[k] = v
			}
			return emit(out)
		}
		rows, _ := resp.Data["installs"].([]any)
		for _, r := range rows {
			m, _ := r.(map[string]any)
			logf("last=%s  reports=%s  version=%s  %s/%s  gpu=%s  country=%s  newest=%s\n", str(m["last_seen"]), str(m["reports"]), str(m["app_version"]),
				str(m["os"]), str(m["arch"]), str(m["gpu"]), str(m["country"]), str(m["newest_report_id"]))
		}
		logf("%s installation(s). %s report(s) do not name one.\n", str(resp.Data["total"]), str(resp.Data["reports_without_install"]))
		if next := str(resp.Data["next_page"]); next != "" {
			logf("More: --page %s\n", next)
		}
		return nil
	},
}

var playSessionsCmd = &cobra.Command{
	Use:   "sessions [session-id]",
	Short: "List the runs of the game, or show one from start to end",
	Long: `Without an id, list the runs of the game, newest first, and the share of them
that did not crash. A run ends clean, crashed, frozen, or lost when the game
stopped without a word, for example after a power cut.

With the session_id of a crash, show everything that happened in that run in
order: launch events, game events, crashes and bug reports.

Only players who agreed to a record of play sessions are counted. A session
never says who played.

` + crashAuthNote,
	Example: "  chauffeur crashes sessions --ending lost --since 7d\n  chauffeur crashes sessions 0f1e2d3c4b5a69788796a5b4c3d2e1f0",
	Args:    cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		path := "/tool/sessions"
		if len(args) == 1 {
			id, err := canonicalCrashID(args[0])
			if err != nil {
				return err
			}
			path += "/" + url.PathEscape(id)
		} else {
			q := url.Values{"limit": {"100"}}
			for flag, name := range map[string]string{"ending": "ending", "build-id": "build_id", "version": "version", "platform": "platform"} {
				if value, _ := cmd.Flags().GetString(flag); strings.TrimSpace(value) != "" {
					q.Set(name, strings.TrimSpace(value))
				}
			}
			raw, _ := cmd.Flags().GetString("since")
			since, err := parseSince(raw, time.Now())
			if err != nil {
				return err
			}
			if !since.IsZero() {
				q.Set("since", since.UTC().Format(time.RFC3339))
			}
			page, _ := cmd.Flags().GetInt("page")
			if page < 1 {
				return usageErrorf("--page starts at 1")
			}
			q.Set("page", strconv.Itoa(page))
			path += "?" + q.Encode()
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := c.GetJSON(path)
		if err != nil {
			return friendlyCrashError(err)
		}
		if jsonOutput {
			out := map[string]any{"ok": true}
			for k, v := range resp.Data {
				out[k] = v
			}
			return emit(out)
		}
		if len(args) == 1 {
			printPlaySession(resp.Data)
			return nil
		}
		rows, _ := resp.Data["sessions"].([]any)
		for _, r := range rows {
			m, _ := r.(map[string]any)
			logln(playSessionLine(m))
		}
		logf("%s session(s).", str(resp.Data["total"]))
		if share, ok := resp.Data["crash_free"].(float64); ok {
			// Rounded down, so that one crash never reads as 100%.
			logf(" %.1f%% of the ended ones did not crash.", math.Floor(share*1000)/10)
		}
		logln("")
		if recording, ok := resp.Data["recording"].(bool); ok && !recording {
			logln("Blazium does not record play sessions at the moment.")
		}
		if next := str(resp.Data["next_page"]); next != "" {
			logf("More: --page %s\n", next)
		}
		return nil
	},
}

func playSessionLine(m map[string]any) string {
	return fmt.Sprintf("%s  %s  %s  %ss  version=%s  %s/%s  scene=%s  crashes=%s  errors=%s", str(m["id"]), str(m["started_at"]), str(m["ending"]), str(m["seconds"]),
		str(m["app_version"]), str(m["platform"]), str(m["arch"]), str(m["scene"]), str(m["crashes"]), str(m["errors"]))
}

func printPlaySession(data map[string]any) {
	session, _ := data["session"].(map[string]any)
	logln(playSessionLine(session))
	steps, _ := data["timeline"].([]any)
	for _, s := range steps {
		m, _ := s.(map[string]any)
		line := fmt.Sprintf("  %s  %s", str(m["at"]), str(m["kind"]))
		for _, key := range []string{"name", "title", "report_id"} {
			if text := str(m[key]); text != "" {
				line += "  " + text
			}
		}
		logln(line)
	}
	if cut, _ := data["timeline_cut"].(bool); cut {
		logln("  Only the first 500 events are listed.")
	}
}

var crashOverviewCmd = &cobra.Command{
	Use:   "overview",
	Short: "Compare the crashes of the last days with the days before",
	Long: `Show the crashes of players in the last 7, 14 or 30 UTC days against the same number
of days before, with the largest, the newest and the returned crash groups.

` + crashAuthNote,
	Example: "  chauffeur crashes overview\n  chauffeur crashes overview --days 30 --build-id 8d1f...\n  chauffeur crashes overview --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		days, _ := cmd.Flags().GetInt("days")
		if days != 7 && days != 14 && days != 30 {
			return usageErrorf("--days is 7, 14 or 30")
		}
		q := url.Values{"days": {strconv.Itoa(days)}}
		if build, _ := cmd.Flags().GetString("build-id"); strings.TrimSpace(build) != "" {
			q.Set("build_id", strings.TrimSpace(build))
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := c.GetJSON("/tool/crash-overview?" + q.Encode())
		if err != nil {
			return friendlyCrashError(err)
		}
		if jsonOutput {
			out := map[string]any{"ok": true}
			for k, v := range resp.Data {
				out[k] = v
			}
			return emit(out)
		}
		now, _ := resp.Data["totals"].(map[string]any)
		before, compared := resp.Data["before"].(map[string]any)
		for _, row := range [][2]string{{"reports", "Crashes"}, {"installs", "Installations"}, {"problems", "Crash groups"}, {"new_problems", "New groups"}} {
			line := fmt.Sprintf("%-14s %s", row[1], str(now[row[0]]))
			if compared {
				line += "  before " + str(before[row[0]])
			}
			logln(line)
		}
		if !compared {
			logln("No comparison: the project or its plan's history does not reach that far back.")
		}
		for _, row := range [][2]string{{"top", "Largest"}, {"new", "New"}, {"returned", "Came back"}} {
			groups, _ := resp.Data[row[0]].([]any)
			for _, g := range groups {
				m, _ := g.(map[string]any)
				logf("%-10s %s  count=%s  %s\n", row[1], str(m["uid"]), str(m["count"]), str(m["title"]))
			}
		}
		return nil
	},
}

var crashSetupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Check which parts of crash reporting have worked",
	Long: `Show when the last build, launch, setup test, crash, dump, symbol file and readable
stack of the game arrived, and which reports were refused in the last week.

` + crashAuthNote,
	Example: "  chauffeur crashes setup\n  chauffeur crashes setup --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := c.GetJSON("/tool/crash-setup")
		if err != nil {
			return friendlyCrashError(err)
		}
		if jsonOutput {
			out := map[string]any{"ok": true}
			for k, v := range resp.Data {
				out[k] = v
			}
			return emit(out)
		}
		steps, _ := resp.Data["steps"].([]any)
		for _, s := range steps {
			m, _ := s.(map[string]any)
			at := str(m["at"])
			if at == "" {
				at = "not yet"
			}
			logf("%-8s %s\n", str(m["step"]), at)
		}
		refusals, _ := resp.Data["refusals"].([]any)
		for _, r := range refusals {
			m, _ := r.(map[string]any)
			logf("Refused %s time(s), last on %s: %s %s\n", str(m["count"]), str(m["last_day"]), str(m["message"]), str(m["fix"]))
		}
		return nil
	},
}

var crashGetCmd = &cobra.Command{
	Use:   "get <crash-id>",
	Short: "Show one crash report: metadata, analysis and which files exist",
	Long: `Show one crash report as JSON: build, platform, the player's message, the game's
own metadata, any analysis, and whether a dump, log and stack trace exist.

Use --summary-only to print just identifiers, file and symbol flags and the
missing module count. The CLI filters the response locally before printing.

` + crashAuthNote,
	Example: "  chauffeur crashes get 8d1f2c3e-0000-4000-8000-000000000000",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := canonicalCrashID(args[0])
		if err != nil {
			return err
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		summary, err := cmd.Flags().GetBool("summary-only")
		if err != nil {
			return err
		}
		resp, err := c.GetJSON("/tool/crashes/" + url.PathEscape(id))
		if err != nil {
			if summary {
				// The service error may quote part of the original report.
				return fmt.Errorf("could not read the crash summary; check the report ID and your access")
			}
			return friendlyCrashError(err)
		}
		if summary {
			resp.Data, err = crashSummary(resp.Data, id)
			if err != nil {
				return err
			}
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "crash": resp.Data})
		}
		return emitOrPrint(resp.Data)
	},
}

var crashStackCmd = &cobra.Command{
	Use:   "stack <crash-id>",
	Short: "Print a crash's stack trace, or save it with --out",
	Long: `Print the stackwalk of a crash. It is text and may be long; --out saves it to a
file instead. A stack trace exists only when the crash had a dump and symbols
for its build.

` + crashAuthNote,
	Example: "  chauffeur crashes stack 8d1f2c3e-0000-4000-8000-000000000000\n  chauffeur crashes stack 8d1f2c3e-0000-4000-8000-000000000000 --out stack.txt",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := canonicalCrashID(args[0])
		if err != nil {
			return err
		}
		out, _ := cmd.Flags().GetString("out")
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		text, err := c.GetText("/tool/crashes/"+url.PathEscape(id)+"/stack", maxStackBytes)
		if err != nil {
			return friendlyCrashError(err)
		}
		if out != "" {
			if err := writePrivateFile(out, []byte(text)); err != nil {
				return err
			}
			if jsonOutput {
				return emit(map[string]any{"ok": true, "crash_id": id, "file": out, "bytes": len(text)})
			}
			logf("Saved %s (%s)\n", out, sizeText(int64(len(text))))
			return nil
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "crash_id": id, "stack": text})
		}
		_, err = fmt.Fprint(stdout, termText(text))
		return err
	},
}

// crashFileCmd is "crashes dump" and "crashes log": one raw file to --out.
func crashFileCmd(kind, what string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   kind + " <crash-id>",
		Short: "Download a crash's " + what,
		Long: "Download a crash's " + what + " to the file named by --out. It is streamed to disk, resumed after a\n" +
			"dropped connection, and replaces --out only when complete. --max-size caps the size.\n\n" + crashAuthNote,
		Example: "  chauffeur crashes " + kind + " 8d1f2c3e-0000-4000-8000-000000000000 --out crash." + map[string]string{"dump": "dmp", "log": "txt"}[kind],
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := canonicalCrashID(args[0])
			if err != nil {
				return err
			}
			out, _ := cmd.Flags().GetString("out")
			maxSize, err := maxSizeFlag(cmd)
			if err != nil {
				return err
			}
			c, err := deployClient(cmd)
			if err != nil {
				return err
			}
			quiet, _ := cmd.Flags().GetBool("quiet")
			res, err := c.pullCrashFile(id, kind, out, largeOpts{MaxBytes: maxSize, Quiet: quiet, Label: filepath.Base(out)})
			if err != nil {
				return err
			}
			if jsonOutput {
				return emit(map[string]any{"ok": true, "crash_id": id, "kind": kind, "file": out, "bytes": res.Bytes})
			}
			logf("Saved %s (%s)\n", out, sizeText(res.Bytes))
			return nil
		},
	}
	cmd.Flags().String("out", "", "File to write")
	_ = cmd.MarkFlagRequired("out")
	addDownloadFlags(cmd)
	return cmd
}

// addDownloadFlags adds the flags every large download shares.
func addDownloadFlags(cmd *cobra.Command) {
	cmd.Flags().String("max-size", "2GiB", "Refuse a file larger than this, such as 500MiB or 4GiB")
	cmd.Flags().Bool("quiet", false, "No progress lines on stderr")
}

func maxSizeFlag(cmd *cobra.Command) (int64, error) {
	raw, _ := cmd.Flags().GetString("max-size")
	return parseSize(raw)
}

// parseSize reads 500, 500KB, 10MiB, 2GiB. KB, MB and GB are the same as KiB, MiB and GiB.
func parseSize(raw string) (int64, error) {
	s := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
	if s == "" {
		return defaultMaxDownload, nil
	}
	mult := int64(1)
	for _, u := range []struct {
		suf string
		m   int64
	}{{"kib", 1 << 10}, {"mib", 1 << 20}, {"gib", 1 << 30}, {"kb", 1 << 10}, {"mb", 1 << 20}, {"gb", 1 << 30}, {"b", 1}} {
		if t, ok := strings.CutSuffix(s, u.suf); ok {
			s, mult = t, u.m
			break
		}
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n <= 0 || n*float64(mult) > float64(64<<30) {
		return 0, usageErrorf("--max-size must be a size such as 500MiB or 4GiB, at most 64GiB")
	}
	return int64(n * float64(mult)), nil
}

// crashLink asks for a short-lived download link for one crash artifact.
func (c *Client) crashLink(id, kind string) (map[string]any, error) {
	resp, err := c.GetJSON("/tool/crashes/" + url.PathEscape(id) + "/download?kind=" + url.QueryEscape(kind))
	if err != nil {
		return nil, friendlyCrashError(err)
	}
	if str(resp.Data["url"]) == "" {
		return nil, fmt.Errorf("the service sent no download link for the %s", kind)
	}
	return resp.Data, nil
}

func (c *Client) pullCrashFile(id, kind, dest string, o largeOpts) (largeResult, error) {
	link, err := c.crashLink(id, kind)
	if err != nil {
		return largeResult{}, err
	}
	o.Refetch = func() (string, error) {
		d, err := c.crashLink(id, kind)
		if err != nil {
			return "", err
		}
		return str(d["url"]), nil
	}
	return c.DownloadLarge(str(link["url"]), dest, o)
}

// GetText reads a text/plain route under the deploy key, up to limit bytes.
func (c *Client) GetText(endpoint string, limit int64) (string, error) {
	req, err := c.newRequest(http.MethodGet, c.buildURL(endpoint), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/plain, application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", &networkError{err: scrubError(err, c.secretKey, c.accessToken)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return "", &networkError{err: fmt.Errorf("reading the response: %w", err)}
	}
	if resp.StatusCode == http.StatusOK && int64(len(raw)) <= limit {
		return string(raw), nil
	}
	if int64(len(raw)) > limit {
		return "", fmt.Errorf("the response is larger than %s", sizeText(limit))
	}
	ae := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	var env APIResponse
	if json.Unmarshal(raw, &env) == nil && env.Error != nil {
		ae.Code, ae.Message, ae.Data = env.Error.Code, env.Error.Message, env.Error.Data
	}
	return "", ae
}

// crashPullItem is the result of pulling one crash.
type crashPullItem struct {
	ID      string   `json:"id"`
	BuildID string   `json:"build_id,omitempty"`
	Time    string   `json:"timestamp,omitempty"`
	Files   []string `json:"files"`
	Kept    []string `json:"kept,omitempty"`
	Skipped []string `json:"skipped,omitempty"`
	Errors  []string `json:"errors,omitempty"`
}

type crashPullOpts struct {
	Dir      string
	Force    bool
	MaxBytes int64
	Quiet    bool
}

// pullCrash saves <id>-crash.json, <id>-dump.dmp, <id>-log.txt and
// <id>-stackwalk.txt into o.Dir. A file already there is kept unless o.Force.
// A file the game has not uploaded yet is skipped, and a later pull fetches it.
func pullCrash(c *Client, id string, o crashPullOpts) crashPullItem {
	item := crashPullItem{ID: id, Files: []string{}}
	fail := func(what string, err error) {
		item.Errors = append(item.Errors, what+": "+err.Error())
	}
	resp, err := c.GetJSON("/tool/crashes/" + url.PathEscape(id))
	if err != nil {
		fail("detail", friendlyCrashError(err))
		return item
	}
	d := resp.Data
	item.BuildID, item.Time = str(d["build_id"]), str(d["timestamp"])

	// target returns the path to write, or "" when the file is kept.
	target := func(suffix string) (string, bool) {
		name := id + suffix
		dest, err := fileInDir(o.Dir, name)
		if err != nil {
			fail(name, err)
			return "", false
		}
		if st, err := os.Lstat(dest); err == nil {
			if !st.Mode().IsRegular() {
				fail(name, fmt.Errorf("%s exists and is not a regular file", name))
				return "", false
			}
			if !o.Force {
				item.Kept = append(item.Kept, name)
				return "", false
			}
		}
		return dest, true
	}
	done := func(name string) { item.Files = append(item.Files, name) }

	if dest, ok := target("-crash.json"); ok {
		raw, _ := json.MarshalIndent(d, "", "  ")
		if err := writePrivateFile(dest, append(raw, '\n')); err != nil {
			fail("crash.json", err)
		} else {
			done(id + "-crash.json")
		}
	}
	for _, f := range []struct{ kind, suffix, flag string }{{"dump", "-dump.dmp", "has_dump"}, {"log", "-log.txt", "has_log"}} {
		if has, _ := d[f.flag].(bool); !has {
			item.Skipped = append(item.Skipped, f.kind+" (none uploaded yet)")
			continue
		}
		dest, ok := target(f.suffix)
		if !ok {
			continue
		}
		_, err := c.pullCrashFile(id, f.kind, dest, largeOpts{MaxBytes: o.MaxBytes, Quiet: o.Quiet, Label: id + f.suffix})
		if ae, isAPI := err.(*apiError); isAPI && ae.Status == http.StatusConflict {
			item.Skipped = append(item.Skipped, f.kind+" (not uploaded yet)")
			continue
		}
		if err != nil {
			fail(f.kind, err)
			continue
		}
		done(id + f.suffix)
	}
	if has, _ := d["has_stack"].(bool); !has {
		item.Skipped = append(item.Skipped, "stack (not available)")
	} else if dest, ok := target("-stackwalk.txt"); ok {
		text, err := c.GetText("/tool/crashes/"+url.PathEscape(id)+"/stack", maxStackBytes)
		if err == nil {
			err = writePrivateFile(dest, []byte(text))
		}
		if err != nil {
			fail("stack", friendlyCrashError(err))
		} else {
			done(id + "-stackwalk.txt")
		}
	}
	return item
}

// writeCrashIndex merges items into <dir>/index.json, newest run last, so a
// periodic pull keeps one index of everything it has fetched.
func writeCrashIndex(dir string, items []crashPullItem) error {
	path, err := fileInDir(dir, "index.json")
	if err != nil {
		return err
	}
	byID := map[string]json.RawMessage{}
	var order []string
	if raw, err := readSmallFile(path, 16<<20); err == nil {
		var old struct {
			Crashes []json.RawMessage `json:"crashes"`
		}
		if json.Unmarshal(raw, &old) == nil {
			for _, r := range old.Crashes {
				var k struct {
					ID string `json:"id"`
				}
				if json.Unmarshal(r, &k) == nil && k.ID != "" {
					if _, seen := byID[k.ID]; !seen {
						order = append(order, k.ID)
					}
					byID[k.ID] = r
				}
			}
		}
	}
	for _, it := range items {
		raw, _ := json.Marshal(it)
		if _, seen := byID[it.ID]; !seen {
			order = append(order, it.ID)
		}
		byID[it.ID] = raw
	}
	list := make([]json.RawMessage, 0, len(order))
	for _, id := range order {
		list = append(list, byID[id])
	}
	body, err := json.MarshalIndent(map[string]any{"updated_at": time.Now().UTC().Format(time.RFC3339), "crashes": list}, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(path, append(body, '\n'))
}

func readSmallFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

var crashPullCmd = &cobra.Command{
	Use:   "pull [crash-id]",
	Short: "Save crashes to a directory: dump, log, stack trace and metadata",
	Long: `Save one crash, or every crash that matches the filters, into --dir:

  <id>-crash.json       metadata and analysis
  <id>-dump.dmp         the minidump
  <id>-log.txt          the game's log
  <id>-stackwalk.txt    the symbolicated stack trace, when there is one
  index.json            every crash pulled into this directory

A file already in --dir is kept (--force fetches it again), so a periodic job
only downloads what is new. A dump or log the game has not uploaded yet is
skipped and fetched by the next run. Downloads are streamed to disk, resumed
after a dropped connection and checked before they replace anything. One failed
crash does not stop the others; the command exits 2 when any failed.

Without an id, name what to pull with a filter such as --since, --build-id,
--group, --code or --scene, or with --limit.

` + crashAuthNote,
	Example: `  chauffeur crashes pull 8d1f2c3e-0000-4000-8000-000000000000 --dir ./crashes
  chauffeur crashes pull --since 24h --dir ./crashes
  chauffeur crashes pull --build-id 8d1f... --limit 20 --dir ./crashes --json`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, _ := cmd.Flags().GetString("dir")
		force, _ := cmd.Flags().GetBool("force")
		quiet, _ := cmd.Flags().GetBool("quiet")
		limit, _ := cmd.Flags().GetInt("limit")
		maxSize, err := maxSizeFlag(cmd)
		if err != nil {
			return err
		}
		f, err := crashFilterFrom(cmd)
		if err != nil {
			return err
		}
		var ids []string
		if len(args) == 1 {
			id, err := canonicalCrashID(args[0])
			if err != nil {
				return err
			}
			ids = []string{id}
		} else if f == (crashFilter{}) && !cmd.Flags().Changed("limit") {
			return usageErrorf("name what to pull: a crash id, or --since, --build-id, --group, --code, --same-install-as, --scene, --country or --limit")
		}
		if limit < 1 || limit > 100000 {
			return usageErrorf("--limit must be 1-100000")
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			rows, _, err := listCrashes(c, f, min(limit, 100), "", true, limit)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if id, err := canonicalCrashID(str(r["id"])); err == nil {
					ids = append(ids, id)
				}
			}
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		o := crashPullOpts{Dir: dir, Force: force, MaxBytes: maxSize, Quiet: quiet}
		items, failed := pullCrashes(c, ids, o)
		if err := writeCrashIndex(dir, items); err != nil {
			return err
		}
		return crashPullResult(dir, items, failed)
	},
}

func pullCrashes(c *Client, ids []string, o crashPullOpts) (items []crashPullItem, failed int) {
	for _, id := range ids {
		it := pullCrash(c, id, o)
		if len(it.Errors) > 0 {
			failed++
		}
		items = append(items, it)
		if !jsonOutput {
			switch {
			case len(it.Errors) > 0:
				logf("%s  failed: %s\n", id, strings.Join(it.Errors, "; "))
			case len(it.Files) > 0:
				logf("%s  saved %s\n", id, strings.Join(it.Files, ", "))
			default:
				logf("%s  up to date\n", id)
			}
		}
	}
	return items, failed
}

func crashPullResult(dir string, items []crashPullItem, failed int) error {
	if jsonOutput {
		if err := emit(map[string]any{"ok": failed == 0, "dir": dir, "crashes": items, "count": len(items), "failed": failed}); err != nil {
			return err
		}
	} else {
		logf("%d crash(es), %d failed. Index: %s\n", len(items), failed, filepath.Join(dir, "index.json"))
	}
	if failed > 0 {
		return &partialError{msg: fmt.Sprintf("%d of %d crash(es) could not be pulled", failed, len(items))}
	}
	return nil
}

func init() {
	crashFlags(crashesCmd)
	crashesCmd.Flags().Int("limit", 100, "Most crashes to list (1-100000)")
	crashesCmd.Flags().Bool("all", false, "Follow the cursor until the list ends or --limit is reached")
	crashesCmd.Flags().String("cursor", "", "Continue from the cursor a previous page printed as next")

	crashGetCmd.Flags().Bool("summary-only", false, "Only print IDs, file and symbol flags and the missing module count")
	crashStackCmd.Flags().String("out", "", "Save the stack trace to this file instead of printing it")

	crashFlags(crashPullCmd)
	crashPullCmd.Flags().String("dir", ".", "Directory to save into")
	crashPullCmd.Flags().Bool("force", false, "Fetch files again even when they are already in --dir")
	crashPullCmd.Flags().Int("limit", 100000, "Most crashes to pull (1-100000)")
	addDownloadFlags(crashPullCmd)

	crashInstallsCmd.Flags().Int("page", 1, "Page to show, 100 installations each")

	crashOverviewCmd.Flags().Int("days", 7, "Days to add up: 7, 14 or 30")
	crashOverviewCmd.Flags().String("build-id", "", "Only crashes of this build")
	playSessionsCmd.Flags().String("ending", "", "Only runs that ended this way: running, clean, crashed, frozen or lost")
	playSessionsCmd.Flags().String("build-id", "", "Only runs of this build")
	playSessionsCmd.Flags().String("version", "", "Only runs of this version")
	playSessionsCmd.Flags().String("platform", "", "Only runs on this system, such as windows")
	playSessionsCmd.Flags().String("since", "", "Only runs that started since a duration ago (90m, 24h, 7d) or an RFC 3339 time")
	playSessionsCmd.Flags().Int("page", 1, "Page to show, 100 runs each")

	crashesCmd.AddCommand(newCrashTestCmd(), crashOverviewCmd, crashSetupCmd, crashGroupsCmd, playSessionsCmd, crashInstallsCmd, crashGetCmd, crashStackCmd,
		crashFileCmd("dump", "minidump"), crashFileCmd("log", "log"), crashPullCmd)
	rootCmd.AddCommand(crashesCmd)
}
