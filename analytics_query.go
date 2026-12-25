package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const analyticsReadScope = "mcp:analytics.read"

// question is what the flags of analytics query and analytics export ask.
type question struct {
	metrics, by, filters              []string
	from, to, step, sort, compare, in string
	limit, offset                     int
}

func (q *question) flags(c *cobra.Command) {
	f := c.Flags()
	f.StringSliceVar(&q.metrics, "metrics", nil, "Numbers to ask for, such as new_players,retention_day_1. Write events:level_end to count one event")
	f.StringVar(&q.from, "from", "", "First day, as 2026-12-01 or an RFC 3339 time (default 30 days before --to)")
	f.StringVar(&q.to, "to", "", "First day that is not counted (default now)")
	f.StringVar(&q.step, "step", "", "hour, day, week, month or total (default day)")
	f.StringSliceVar(&q.by, "by", nil, "Split by one or two names, such as country,platform")
	f.StringArrayVar(&q.filters, "filter", nil, "Count only what matches: country=DE, country!=DE, referrer~reddit, field.score>10, field.score<10. Repeat it to need all of them")
	f.StringVar(&q.compare, "compare-to", "", "previous_period, or two days as 2026-11-01..2026-12-01")
	f.StringVar(&q.sort, "sort", "", "Sort groups by a number or a name. Put - before it for the largest first")
	f.IntVar(&q.limit, "limit", 0, "Groups to return, 1 to 200 (default 50)")
	f.IntVar(&q.offset, "offset", 0, "Groups to skip")
	f.StringVar(&q.in, "in", "", "Read the question from a JSON file, or - for standard input. Flags replace what it says")
}

var filterTest = regexp.MustCompile(`^([A-Za-z0-9_.\-]+)(!=|=|~|>|<)(.*)$`)

// body is the question as the service reads it. The service checks the names, so
// that a new number works without a new chauffeur.
func (q *question) body(cmd *cobra.Command, game string) (map[string]any, error) {
	body := map[string]any{}
	if q.in != "" {
		raw, err := readQuestion(q.in)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &body); err != nil || body == nil {
			return nil, usageErrorf("%s is not a JSON object with a question", q.in)
		}
	}
	if len(q.metrics) > 0 {
		var metrics []any
		used := map[string]bool{}
		for _, m := range q.metrics {
			name, event, ok := strings.Cut(strings.TrimSpace(m), ":")
			if !ok {
				metrics = append(metrics, name)
				continue
			}
			metrics = append(metrics, map[string]any{"metric": name, "event": event, "as": metricLabel(used, name, event)})
		}
		body["metrics"] = metrics
	}
	if body["metrics"] == nil {
		return nil, usageErrorf("name the numbers with --metrics. chauffeur analytics metrics lists them")
	}
	for key, value := range map[string]string{"from": q.from, "to": q.to, "step": q.step, "sort": q.sort} {
		if value != "" {
			body[key] = value
		}
	}
	if len(q.by) > 0 {
		body["group_by"] = q.by
	}
	if q.limit != 0 {
		body["limit"] = q.limit
	}
	if cmd.Flags().Changed("offset") {
		body["offset"] = q.offset
	}
	if q.compare != "" {
		if from, to, ok := strings.Cut(q.compare, ".."); ok {
			body["compare_to"] = map[string]any{"from": from, "to": to}
		} else {
			body["compare_to"] = q.compare
		}
	}
	if len(q.filters) > 0 {
		var all []any
		for _, raw := range q.filters {
			one, err := readFilter(raw)
			if err != nil {
				return nil, err
			}
			all = append(all, one)
		}
		body["filters"] = map[string]any{"and": all}
	}
	// --game comes before the file, and the file before BLAZIUM_GAME_UID.
	if game != "" && (body["games"] == nil || cmd.Flags().Changed("game")) {
		body["games"] = []string{game}
	}
	if body["games"] == nil {
		return nil, usageErrorf("the game is missing: pass --game or set BLAZIUM_GAME_UID to the game's UID")
	}
	return body, nil
}

// metricLabel keeps two events apart in one answer. The service allows 64 bytes.
func metricLabel(used map[string]bool, name, event string) string {
	for i := 1; ; i++ {
		label, end := name+"_"+event, ""
		if i > 1 {
			end = "_" + strconv.Itoa(i)
		}
		for len(label)+len(end) > 64 {
			_, last := utf8.DecodeLastRuneInString(label)
			label = label[:len(label)-last]
		}
		if label += end; !used[label] {
			used[label] = true
			return label
		}
	}
}

func readFilter(raw string) (map[string]any, error) {
	m := filterTest.FindStringSubmatch(raw)
	if m == nil {
		return nil, usageErrorf("--filter %q is not like country=DE, country!=DE, referrer~reddit or field.score>10", raw)
	}
	name, value := m[1], m[3]
	switch m[2] {
	case "=":
		return map[string]any{"field": name, "is": value}, nil
	case "!=":
		return map[string]any{"field": name, "is_not": value}, nil
	case "~":
		return map[string]any{"field": name, "contains": value}, nil
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return nil, usageErrorf("--filter %q needs a number after %s", raw, m[2])
	}
	if m[2] == ">" {
		return map[string]any{"field": name, "greater_than": n}, nil
	}
	return map[string]any{"field": name, "less_than": n}, nil
}

func readQuestion(path string) ([]byte, error) {
	const most = 64 << 10
	var from io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, usageErrorf("%v", err)
		}
		defer f.Close()
		from = f
	}
	raw, err := io.ReadAll(io.LimitReader(from, most+1))
	if err != nil {
		return nil, usageErrorf("reading %s: %v", path, err)
	}
	if len(raw) > most {
		return nil, usageErrorf("%s is larger than 64 KB", path)
	}
	return raw, nil
}

// queryHint adds the name that the service expected to its refusal.
func queryHint(err error, action string) error {
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == 400 {
		// The message already names the closest one when there is one.
		if closest, _ := ae.Beside["closest"].(string); closest != "" {
			return err
		}
		if allowed, _ := ae.Beside["allowed"].([]any); len(allowed) > 0 {
			names := make([]string, len(allowed))
			for i, v := range allowed {
				names[i], _ = v.(string)
			}
			ae.Message += ". It can be " + strings.Join(names, ", ")
		}
	}
	return signInHint(err, action, analyticsReadScope)
}

const queryPath = "/private/analytics/query"

func newAnalyticsQueryCmd() *cobra.Command {
	q := &question{}
	c := &cobra.Command{
		Use: "query --metrics new_players,retention_day_1", Args: cobra.NoArgs,
		Short: "Ask for numbers of your game: players, retention, sessions, events, store visits and sales",
		Long: `Ask for numbers of your game over a period, split, filtered and compared as you like.
chauffeur analytics metrics lists the numbers and the names they can be split by.

A deploy key cannot do this. Set BLAZIUM_BEARER_TOKEN to a developer login token
or to an API key with the mcp:analytics.read scope, and name the game with --game
or BLAZIUM_GAME_UID.

- in the table means that there is no value, for example because the ratio has too
few players. * means that the number can still change.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, body, err := q.ready(cmd, "analytics query")
			if err != nil {
				return err
			}
			resp, err := retrySafely(func() (*APIResponse, error) { return client.PostJSON(queryPath, body) })
			if err != nil {
				return queryHint(err, "analytics query")
			}
			if jsonOutput {
				return emit(resp.Data)
			}
			return printAnswer(resp.Data)
		},
	}
	q.flags(c)
	return c
}

func (q *question) ready(cmd *cobra.Command, action string) (*Client, map[string]any, error) {
	client, game, err := signedInClient(cmd, action, analyticsReadScope)
	if err != nil {
		return nil, nil, err
	}
	body, err := q.body(cmd, game)
	return client, body, err
}

func newAnalyticsExportCmd() *cobra.Command {
	q := &question{}
	raw := &rawExportOpts{}
	var out string
	c := &cobra.Command{
		Use:   "export [--metrics active_players --out players.csv | --format jsonl.gz --out events.jsonl.gz]",
		Args:  cobra.NoArgs,
		Short: "Export query results as CSV or export raw analytics events (.jsonl.gz or .parquet)",
		Long: `Export analytics data in two modes:

1. Query CSV mode (pass --metrics or --in, and --out): asks the same as chauffeur analytics query
   and saves the answer as a CSV with one row per game, group and step.
2. Raw events mode (pass --raw, --format, --event, --build, --origin, --wait, --job, or --list):
   queues an async job over chosen UTC dates within your plan's history (45 days Free, 1 year Grow,
   5 years Scale) as compressed JSON Lines (.jsonl.gz) or Parquet (.parquet). IP addresses, device
   fingerprints, and account IDs are removed; the per-game install_hash stays. Once exported, you
   are responsible for exported copies, including handling player deletion requests.

A deploy key cannot do this. Set BLAZIUM_BEARER_TOKEN to a developer login token
or to an API key with the mcp:analytics.read (or mcp:analytics.write for new raw exports) scope.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			hasQueryFlags := len(q.metrics) > 0 || q.in != ""
			if raw.active(cmd, out) {
				if hasQueryFlags {
					return usageErrorf("do not mix --metrics/--in CSV query flags with raw event export flags")
				}
				return raw.run(cmd, q.from, q.to, out)
			}
			if out == "" {
				return usageErrorf("name the file with --out, or use --out - to print it")
			}
			if out == "-" && jsonOutput {
				return usageErrorf("--out - prints the CSV, so it cannot be used with --json")
			}
			if out == "-" {
				stdoutIsData = true
				defer func() { stdoutIsData = false }()
			}
			client, body, err := q.ready(cmd, "analytics export")
			if err != nil {
				return err
			}
			file, more, err := exportCSV(client, body)
			if err != nil {
				return queryHint(err, "analytics export")
			}
			all, err := csv.NewReader(bytes.NewReader(file)).ReadAll()
			if err != nil || len(all) == 0 {
				return &apiError{Status: 200, Message: "the service sent a CSV that cannot be read"}
			}
			rows := len(all) - 1
			if out == "-" {
				if st, statErr := os.Stdout.Stat(); stdout == io.Writer(os.Stdout) && statErr == nil && st.Mode()&os.ModeCharDevice != 0 {
					// A game can send a name with codes that change the terminal.
					file = []byte(termText(string(file)))
				}
				_, err := stdout.Write(file)
				return err
			}
			if err := writeFileNoFollow(out, file, 0o644); err != nil {
				return err
			}
			if jsonOutput {
				result := map[string]any{"file": out, "lines": rows}
				if more > 0 {
					result["next_offset"] = more
				}
				return emit(result)
			}
			logf("Saved %d lines to %s\n", rows, out)
			if more > 0 {
				logf("There are more groups. Add --offset %d for the next ones.\n", more)
			}
			return nil
		},
	}
	q.flags(c)
	raw.flags(c)
	c.Flags().StringVar(&out, "out", "", "Output file path (CSV for --metrics, or .jsonl.gz/.parquet for raw exports; - prints CSV)")
	return c
}

// exportPageWait keeps a long export under the service's 60 questions a minute.
var exportPageWait = 1100 * time.Millisecond

// exportCSV reads every page when the question has no limit of its own. more is
// the next offset when groups are left out.
func exportCSV(client *Client, body map[string]any) (file []byte, more int, err error) {
	_, limited := body["limit"]
	if !limited {
		body["limit"] = 200
	}
	for {
		var next string
		var page []byte
		_, err := retrySafely(func() (*APIResponse, error) {
			raw, header, err := client.PostForCSV(queryPath, body)
			page, next = raw, header.Get("X-Next-Offset")
			return nil, err
		})
		var ae *apiError
		if size, _ := body["limit"].(int); !limited && size > 1 && errors.As(err, &ae) && ae.Status == 400 && strings.Contains(ae.Message, "too many rows") {
			body["limit"] = size / 2
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		if len(file) > 0 {
			// Only the first page keeps the names of the columns.
			names := csv.NewReader(bytes.NewReader(page))
			if _, err := names.Read(); err != nil {
				return nil, 0, &apiError{Status: 200, Message: "the service sent a CSV that cannot be read"}
			}
			page = page[names.InputOffset():]
		}
		file = append(file, page...)
		if next == "" {
			return file, 0, nil
		}
		offset, err := strconv.Atoi(next)
		if err != nil || offset <= 0 {
			return nil, 0, &apiError{Status: 200, Message: "the service sent a wrong X-Next-Offset"}
		}
		if limited {
			return file, offset, nil
		}
		if before, ok := body["offset"].(int); ok && offset <= before {
			return nil, 0, &apiError{Status: 200, Message: "the service sent the same page twice"}
		}
		body["offset"] = offset
		time.Sleep(exportPageWait)
	}
}

func newAnalyticsMetricsCmd() *cobra.Command {
	return &cobra.Command{
		Use: "metrics", Args: cobra.NoArgs,
		Short: "List the numbers that analytics query can give, and what they can be split by",
		Long: `List every number of chauffeur analytics query, with its meaning and the names it can
be split and filtered by.

A deploy key cannot do this. Set BLAZIUM_BEARER_TOKEN to a developer login token
or to an API key with the mcp:analytics.read scope. No game is needed.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, err := signedInClient(cmd, "analytics metrics", analyticsReadScope)
			if err != nil {
				return err
			}
			resp, err := retrySafely(func() (*APIResponse, error) { return client.GetJSON("/private/analytics/metrics") })
			if err != nil {
				return queryHint(err, "analytics metrics")
			}
			if jsonOutput {
				return emit(resp.Data)
			}
			list, _ := resp.Data["metrics"].([]any)
			fields := map[string][]string{}
			var sources []string
			for _, v := range list {
				m, _ := v.(map[string]any)
				logf("%-26v %v\n", m["name"], m["meaning"])
				source, _ := m["source"].(string)
				if _, seen := fields[source]; !seen {
					sources = append(sources, source)
					names := []string{}
					all, _ := m["fields"].([]any)
					for _, f := range all {
						name, _ := f.(string)
						names = append(names, name)
					}
					fields[source] = names
				}
			}
			logf("\nSplit and filter by:\n")
			for _, source := range sources {
				var names []string
				for _, v := range list {
					if m, _ := v.(map[string]any); m["source"] == source {
						name, _ := m["name"].(string)
						names = append(names, name)
					}
				}
				logf("  %s: %s\n    for %s\n", source, strings.Join(fields[source], ", "), strings.Join(names, ", "))
			}
			return nil
		},
	}
}

// answered is the part of the answer that the table shows.
type answered struct {
	Step    string   `json:"step"`
	GroupBy []string `json:"group_by"`
	Metrics []struct {
		Name     string `json:"name"`
		Unit     string `json:"unit"`
		Currency string `json:"currency"`
	} `json:"metrics"`
	Games []struct {
		Name            string `json:"name"`
		GameUID         string `json:"game_uid"`
		From            string `json:"from"`
		To              string `json:"to"`
		Reason          string `json:"reason"`
		LimitedByPlan   bool   `json:"limited_by_plan"`
		FirstAllowedDay string `json:"first_allowed_day"`
		MoreHistoryOn   string `json:"more_history_on"`
		TotalGroups     int    `json:"total_groups"`
		NextOffset      int    `json:"next_offset"`
		CompareTo       *struct {
			From   string `json:"from"`
			To     string `json:"to"`
			Reason string `json:"reason"`
		} `json:"compare_to"`
		Groups []struct {
			Group   map[string]string        `json:"group"`
			Values  map[string]answeredValue `json:"values"`
			Compare map[string]answeredValue `json:"compare"`
			Points  []struct {
				At     string                   `json:"at"`
				Values map[string]answeredValue `json:"values"`
			} `json:"points"`
		} `json:"groups"`
	} `json:"games"`
}

type answeredValue struct {
	Value    *float64 `json:"value"`
	Change   *float64 `json:"change"`
	Complete bool     `json:"complete"`
}

func (v answeredValue) text(unit string) string {
	if v.Value == nil {
		return "-"
	}
	var out string
	switch unit {
	case "ratio":
		out = strconv.FormatFloat(*v.Value*100, 'f', 1, 64) + "%"
	case "cents":
		out = strconv.FormatFloat(*v.Value/100, 'f', 2, 64)
	default:
		out = strconv.FormatFloat(math.Round(*v.Value*100)/100, 'f', -1, 64)
	}
	if !v.Complete {
		out += "*"
	}
	return out
}

func day(at string) string { return strings.TrimSuffix(at, "T00:00:00Z") }

func printAnswer(data map[string]any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	var a answered
	if err := json.Unmarshal(raw, &a); err != nil {
		return &apiError{Status: 200, Message: "the answer has a form that this chauffeur does not know. Use --json, or update chauffeur"}
	}
	cell := func(s string) string { return strings.ReplaceAll(termSafe(s), "\t", " ") }
	for _, g := range a.Games {
		logf("%s  %s to %s (UTC)\n", g.Name, day(g.From), day(g.To))
		if g.LimitedByPlan {
			more := ""
			if g.MoreHistoryOn != "" {
				more = ". " + g.MoreHistoryOn + " shows the whole period"
			}
			logf("Your plan shows days from %s%s\n", g.FirstAllowedDay, more)
		}
		if g.Reason != "" {
			logf("%s\n", g.Reason)
		}
		compared := g.CompareTo != nil && g.CompareTo.Reason == ""
		if compared {
			logf("Compared with %s to %s, over the whole period\n", day(g.CompareTo.From), day(g.CompareTo.To))
		} else if g.CompareTo != nil {
			logf("Not compared: %s\n", g.CompareTo.Reason)
		}
		var table bytes.Buffer
		t := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
		line := func(cells []string) { _, _ = io.WriteString(t, strings.Join(cells, "\t")+"\n") }
		head := slices.Clone(a.GroupBy)
		if a.Step != "total" {
			head = append([]string{"from"}, head...)
		}
		for _, m := range a.Metrics {
			name := m.Name
			if m.Currency != "" {
				name += " (" + m.Currency + ")"
			}
			head = append(head, name)
		}
		for i := range head {
			head[i] = cell(head[i])
		}
		line(head)
		for _, group := range g.Groups {
			row := func(first string, values map[string]answeredValue, compare map[string]answeredValue) {
				var cells []string
				if a.Step != "total" {
					cells = append(cells, cell(first))
				}
				for _, name := range a.GroupBy {
					value := group.Group[name]
					if value == "" {
						value = "(not known)"
					}
					cells = append(cells, cell(value))
				}
				for _, m := range a.Metrics {
					text := values[m.Name].text(m.Unit)
					if before, ok := compare[m.Name]; ok {
						text += " (was " + before.text(m.Unit)
						if before.Change != nil {
							text += ", " + strconv.FormatFloat(*before.Change*100, 'f', 1, 64) + "%"
						}
						text += ")"
					}
					cells = append(cells, text)
				}
				line(cells)
			}
			for _, p := range group.Points {
				row(day(p.At), p.Values, nil)
			}
			if a.Step == "total" {
				row("", group.Values, group.Compare)
			} else if compared || len(group.Points) > 1 {
				row("whole period", group.Values, group.Compare)
			}
		}
		_ = t.Flush()
		if _, err := stdout.Write(table.Bytes()); err != nil {
			return err
		}
		if len(g.Groups) == 0 {
			logf("Nothing matches.\n")
		}
		if g.NextOffset > 0 {
			logf("%d of %d groups. Add --offset %d for the next ones.\n", len(g.Groups), g.TotalGroups, g.NextOffset)
		}
	}
	return nil
}
