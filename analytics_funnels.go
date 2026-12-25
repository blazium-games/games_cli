package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type cliFunnelFilter struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value,omitempty"`
}

type cliFunnelStep struct {
	Event   string            `json:"event"`
	Label   string            `json:"label,omitempty"`
	Filters []cliFunnelFilter `json:"filters,omitempty"`
}

// parseCLIFunnelStep parses a --step flag value into a step definition.
// Syntax: event_name[:field=value[,field2!=value2[,field3>=10]]]
// Example: "level_complete:world=1,score>=100"
func parseCLIFunnelStep(raw string) (cliFunnelStep, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return cliFunnelStep{}, usageErrorf("step cannot be empty")
	}
	eventPart, filterPart, hasFilters := strings.Cut(s, ":")
	event := strings.TrimSpace(eventPart)
	if event == "" {
		return cliFunnelStep{}, usageErrorf("step %q is missing an event name", raw)
	}
	step := cliFunnelStep{Event: event}
	if !hasFilters || strings.TrimSpace(filterPart) == "" {
		return step, nil
	}
	for _, expr := range strings.Split(filterPart, ",") {
		expr = strings.TrimSpace(expr)
		if expr == "" {
			continue
		}
		f, err := parseCLIFunnelFilter(expr)
		if err != nil {
			return cliFunnelStep{}, err
		}
		step.Filters = append(step.Filters, f)
	}
	return step, nil
}

func parseCLIFunnelFilter(expr string) (cliFunnelFilter, error) {
	for _, pair := range []struct {
		sym string
		op  string
	}{
		{"!=", "neq"},
		{">=", "gte"},
		{"<=", "lte"},
		{"~=", "contains"},
		{">", "gt"},
		{"<", "lt"},
		{"=", "eq"},
	} {
		if idx := strings.Index(expr, pair.sym); idx > 0 {
			field := strings.TrimSpace(expr[:idx])
			val := strings.TrimSpace(expr[idx+len(pair.sym):])
			if field == "" {
				return cliFunnelFilter{}, usageErrorf("filter %q is missing a field name", expr)
			}
			return cliFunnelFilter{Field: field, Op: pair.op, Value: val}, nil
		}
	}
	if strings.HasSuffix(expr, "?") {
		field := strings.TrimSpace(strings.TrimSuffix(expr, "?"))
		if field != "" {
			return cliFunnelFilter{Field: field, Op: "exists"}, nil
		}
	}
	return cliFunnelFilter{}, usageErrorf("invalid step filter %q: use field=value, field!=value, field>=num, field~=sub, or field?", expr)
}

func funnelClient(cmd *cobra.Command, action, scope string) (*Client, string, error) {
	if strings.TrimSpace(os.Getenv("BLAZIUM_BEARER_TOKEN")) != "" {
		c, game, err := accountClient(cmd, action, scope)
		if err != nil {
			return nil, "", err
		}
		return c, gameSettingsPath(game, "analytics/funnels"), nil
	}
	c, err := deployClient(cmd)
	if err != nil {
		return nil, "", err
	}
	return c, "/tool/analytics/funnels", nil
}

func (c *Client) postCSV(endpoint string, body any) (string, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := c.newRequest(http.MethodPost, c.buildURL(endpoint), bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/csv")
	c.applyAuth(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", &networkError{err: err}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &apiError{Status: resp.StatusCode, Message: strings.TrimSpace(string(data))}
	}
	return string(data), nil
}

func newAnalyticsFunnelsCmd() *cobra.Command {
	funnelsCmd := &cobra.Command{
		Use:   "funnels",
		Short: "List, create, delete, and query ordered multi-step conversion funnels",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List built-in and saved conversion funnels for a game",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, base, err := funnelClient(cmd, "analytics funnels list", "mcp:analytics.read")
			if err != nil {
				return err
			}
			resp, err := c.GetJSON(base)
			if err != nil {
				return signInHint(err, "analytics funnels list", "mcp:analytics.read")
			}
			if jsonOutput {
				return emit(resp.Data)
			}
			printFunnelList(cmd.OutOrStdout(), resp.Data)
			return nil
		},
	}

	var (
		createName      string
		createDesc      string
		createSteps     []string
		createStepsFile string
		createOrder     string
		createWindow    int64
		createCountUnit string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Save a custom ordered conversion funnel (2 to 10 steps)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(createName) == "" {
				return usageErrorf("--name is required")
			}
			steps, err := loadCLIFunnelSteps(createSteps, createStepsFile)
			if err != nil {
				return err
			}
			if len(steps) < 2 || len(steps) > 10 {
				return usageErrorf("a funnel requires between 2 and 10 steps")
			}
			c, base, err := funnelClient(cmd, "analytics funnels create", "mcp:analytics.write")
			if err != nil {
				return err
			}
			body := map[string]any{
				"name":           strings.TrimSpace(createName),
				"description":    strings.TrimSpace(createDesc),
				"steps":          steps,
				"order_mode":     createOrder,
				"window_seconds": createWindow,
				"count_unit":     createCountUnit,
			}
			resp, err := c.PostJSON(base, body)
			if err != nil {
				return signInHint(err, "analytics funnels create", "mcp:analytics.write")
			}
			if jsonOutput {
				return emit(resp.Data)
			}
			f, _ := resp.Data["funnel"].(map[string]any)
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Created funnel %v (%v)\n", f["name"], f["uid"])
			return nil
		},
	}
	createCmd.Flags().StringVar(&createName, "name", "", "Display name for the funnel (required)")
	createCmd.Flags().StringVar(&createDesc, "description", "", "Optional description")
	createCmd.Flags().StringArrayVar(&createSteps, "step", nil, "Ordered step: event[:field=value,...] (repeat 2 to 10 times)")
	createCmd.Flags().StringVar(&createStepsFile, "steps-file", "", "Optional JSON file containing an array of step objects")
	createCmd.Flags().StringVar(&createOrder, "order", "strict", "Order mode: strict or any")
	createCmd.Flags().Int64Var(&createWindow, "window", 86400, "Max conversion window in seconds from step 1 (0 = full query range)")
	createCmd.Flags().StringVar(&createCountUnit, "unit", "players", "Counting unit: players or sessions")

	deleteCmd := &cobra.Command{
		Use:   "delete <funnel-uid>",
		Short: "Delete a saved conversion funnel",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			uid := strings.TrimSpace(args[0])
			if uid == "" {
				return usageErrorf("funnel uid is required")
			}
			c, base, err := funnelClient(cmd, "analytics funnels delete", "mcp:analytics.write")
			if err != nil {
				return err
			}
			resp, err := c.Delete(base + "/" + url.PathEscape(uid))
			if err != nil {
				return signInHint(err, "analytics funnels delete", "mcp:analytics.write")
			}
			if jsonOutput {
				return emit(resp.Data)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted funnel %s\n", uid)
			return nil
		},
	}

	var (
		qFunnelUID  string
		qSteps      []string
		qStepsFile  string
		qOrder      string
		qWindow     int64
		qUnit       string
		qFrom       string
		qTo         string
		qOrigin     string
		qBuild      string
		qCountry    string
		qPlatform   string
		qFirstBuild string
		qBreakdown  string
		qCompare    string
		qCSV        bool
		qOut        string
	)
	queryCmd := &cobra.Command{
		Use:   "query",
		Short: "Run a saved, built-in (builtin:first_session, builtin:store_to_play), or ad-hoc funnel",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			steps, err := loadCLIFunnelSteps(qSteps, qStepsFile)
			if err != nil {
				return err
			}
			if strings.TrimSpace(qFunnelUID) == "" && len(steps) < 2 {
				return usageErrorf("provide --funnel <uid|builtin:first_session|builtin:store_to_play> or at least two --step flags")
			}
			body := map[string]any{}
			if strings.TrimSpace(qFunnelUID) != "" {
				body["funnel_uid"] = strings.TrimSpace(qFunnelUID)
			}
			if len(steps) > 0 {
				body["steps"] = steps
			}
			if cmd.Flags().Changed("order") {
				body["order_mode"] = qOrder
			}
			if cmd.Flags().Changed("window") {
				body["window_seconds"] = qWindow
			}
			if cmd.Flags().Changed("unit") {
				body["count_unit"] = qUnit
			}
			if qFrom != "" {
				body["from"] = qFrom
			}
			if qTo != "" {
				body["to"] = qTo
			}
			if qOrigin != "" {
				body["origin"] = qOrigin
			}
			if qBuild != "" {
				body["build"] = qBuild
			}
			if qCountry != "" {
				body["country"] = qCountry
			}
			if qPlatform != "" {
				body["platform"] = qPlatform
			}
			if qFirstBuild != "" {
				body["first_build"] = qFirstBuild
			}
			if qBreakdown != "" {
				body["breakdown"] = qBreakdown
			}
			if strings.TrimSpace(qCompare) != "" {
				parts := strings.Split(qCompare, ",")
				if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
					return usageErrorf("--compare-builds requires two comma-separated build IDs, e.g. 1.0.0,1.1.0")
				}
				body["compare_builds"] = []string{strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])}
			}

			c, base, err := funnelClient(cmd, "analytics funnels query", "mcp:analytics.read")
			if err != nil {
				return err
			}
			endpoint := base + "/query"
			if qCSV {
				csvText, err := c.postCSV(endpoint, body)
				if err != nil {
					return signInHint(err, "analytics funnels query", "mcp:analytics.read")
				}
				if qOut != "" {
					return os.WriteFile(qOut, []byte(csvText), 0o644)
				}
				_, _ = fmt.Fprint(cmd.OutOrStdout(), csvText)
				return nil
			}
			resp, err := c.PostJSON(endpoint, body)
			if err != nil {
				return signInHint(err, "analytics funnels query", "mcp:analytics.read")
			}
			if jsonOutput {
				return emit(resp.Data)
			}
			printFunnelQuery(cmd.OutOrStdout(), resp.Data)
			return nil
		},
	}
	queryCmd.Flags().StringVar(&qFunnelUID, "funnel", "", "Saved funnel UID or built-in ID (builtin:first_session, builtin:store_to_play)")
	queryCmd.Flags().StringArrayVar(&qSteps, "step", nil, "Ad-hoc ordered step: event[:field=value,...]")
	queryCmd.Flags().StringVar(&qStepsFile, "steps-file", "", "Optional JSON file containing an array of step objects")
	queryCmd.Flags().StringVar(&qOrder, "order", "strict", "Order mode override: strict or any")
	queryCmd.Flags().Int64Var(&qWindow, "window", 86400, "Conversion window override in seconds (0 = full query range)")
	queryCmd.Flags().StringVar(&qUnit, "unit", "players", "Counting unit override: players or sessions")
	queryCmd.Flags().StringVar(&qFrom, "from", "", "Start date (YYYY-MM-DD or RFC3339)")
	queryCmd.Flags().StringVar(&qTo, "to", "", "End date (YYYY-MM-DD or RFC3339)")
	queryCmd.Flags().StringVar(&qOrigin, "origin", "players", "Event origin: players, all, player, tester, developer, test, server")
	queryCmd.Flags().StringVar(&qBuild, "build", "", "Filter by build ID")
	queryCmd.Flags().StringVar(&qCountry, "country", "", "Filter by two-letter country code")
	queryCmd.Flags().StringVar(&qPlatform, "platform", "", "Filter by platform (windows, linux, macos, web, ...)")
	queryCmd.Flags().StringVar(&qFirstBuild, "first-build", "", "Filter by player's first observed build ID")
	queryCmd.Flags().StringVar(&qBreakdown, "breakdown", "", "Split results by: build, country, platform, or first_build")
	queryCmd.Flags().StringVar(&qCompare, "compare-builds", "", "Compare two builds side-by-side: buildA,buildB")
	queryCmd.Flags().BoolVar(&qCSV, "csv", false, "Output raw CSV instead of formatted summary")
	queryCmd.Flags().StringVar(&qOut, "out", "", "Write CSV output to a file (with --csv)")

	funnelsCmd.AddCommand(listCmd, createCmd, deleteCmd, queryCmd)
	return funnelsCmd
}

func loadCLIFunnelSteps(stepFlags []string, filePath string) ([]cliFunnelStep, error) {
	if strings.TrimSpace(filePath) != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return nil, err
		}
		var steps []cliFunnelStep
		if err := json.Unmarshal(raw, &steps); err != nil {
			return nil, usageErrorf("could not parse --steps-file JSON: %v", err)
		}
		return steps, nil
	}
	if len(stepFlags) == 0 {
		return nil, nil
	}
	out := make([]cliFunnelStep, 0, len(stepFlags))
	for _, raw := range stepFlags {
		st, err := parseCLIFunnelStep(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func printFunnelList(out io.Writer, d map[string]any) {
	if hist, ok := d["history"].(map[string]any); ok {
		_, _ = fmt.Fprintf(out, "History window: %v (since %v)\n", hist["label"], hist["since"])
	}
	if builtins, ok := d["builtins"].([]any); ok && len(builtins) > 0 {
		_, _ = fmt.Fprintln(out, "\nBuilt-in funnels:")
		for _, item := range builtins {
			m, _ := item.(map[string]any)
			steps, _ := m["steps"].([]any)
			_, _ = fmt.Fprintf(out, "  %-24v %-24v %d steps  order=%v unit=%v\n", m["uid"], m["name"], len(steps), m["order_mode"], m["count_unit"])
		}
	}
	saved, _ := d["funnels"].([]any)
	_, _ = fmt.Fprintln(out, "\nSaved funnels:")
	if len(saved) == 0 {
		_, _ = fmt.Fprintln(out, "  (none yet — create one with `chauffeur analytics funnels create`)")
		return
	}
	for _, item := range saved {
		m, _ := item.(map[string]any)
		steps, _ := m["steps"].([]any)
		_, _ = fmt.Fprintf(out, "  %-24v %-24v %d steps  order=%v unit=%v window=%ss\n", m["uid"], m["name"], len(steps), m["order_mode"], m["count_unit"], num(m["window_seconds"]))
	}
}

func printFunnelQuery(out io.Writer, d map[string]any) {
	f, _ := d["funnel"].(map[string]any)
	p, _ := d["period"].(map[string]any)
	_, _ = fmt.Fprintf(out, "Funnel: %v  (order=%v, unit=%v, window=%ss)\n", f["name"], f["order_mode"], f["count_unit"], num(f["window_seconds"]))
	_, _ = fmt.Fprintf(out, "Period: %v to %v  (plan window: %v)\n", p["from"], p["to"], p["history_label"])
	if note, _ := d["linkage_note"].(string); note != "" {
		_, _ = fmt.Fprintf(out, "Note: %s\n", note)
	}
	_, _ = fmt.Fprintf(out, "\n%-4s %-22s %8s %18s %18s %16s %10s\n", "#", "Step", "Count", "Step Conv", "Overall Conv", "Drop-off", "Median s")
	steps, _ := d["steps"].([]any)
	for _, item := range steps {
		st, _ := item.(map[string]any)
		sc, _ := st["step_conversion"].(map[string]any)
		oc, _ := st["overall_conversion"].(map[string]any)
		dr, _ := st["drop_off"].(map[string]any)
		idx := int(floatFrom(st["step_index"])) + 1
		stepConv := fmt.Sprintf("%s/%s (%.1f%%)", num(sc["numerator"]), num(sc["denominator"]), floatFrom(sc["percent"]))
		overallConv := fmt.Sprintf("%s/%s (%.1f%%)", num(oc["numerator"]), num(oc["denominator"]), floatFrom(oc["percent"]))
		dropStr := fmt.Sprintf("%s (%.1f%%)", num(dr["count"]), floatFrom(dr["percent"]))
		_, _ = fmt.Fprintf(out, "%-4d %-22v %8s %18s %18s %16s %10.1f\n",
			idx, st["label"], num(st["count"]), stepConv, overallConv, dropStr, floatFrom(st["median_seconds_from_prev"]))
	}
	if bd, ok := d["biggest_drop"].(map[string]any); ok {
		_, _ = fmt.Fprintf(out, "\nBiggest drop: %v -> %v: lost %s/%s (%.1f%%)\n",
			bd["from_label"], bd["to_label"], num(bd["numerator"]), num(bd["denominator"]), floatFrom(bd["percent"]))
	}
	if cmp, ok := d["comparison"].(map[string]any); ok {
		_, _ = fmt.Fprintf(out, "\nBuild comparison (%v vs %v):\n", cmp["base_build"], cmp["compare_build"])
		deltas, _ := cmp["step_deltas"].([]any)
		for _, item := range deltas {
			dm, _ := item.(map[string]any)
			_, _ = fmt.Fprintf(out, "  %-22v %v: %.1f%% (%s)  %v: %.1f%% (%s)  delta: %+.1f pp\n",
				dm["label"], cmp["base_build"], floatFrom(dm["base_step_rate"]), num(dm["base_count"]),
				cmp["compare_build"], floatFrom(dm["compare_step_rate"]), num(dm["compare_count"]), floatFrom(dm["step_delta_points"]))
		}
	}
}

func floatFrom(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	default:
		return 0
	}
}
