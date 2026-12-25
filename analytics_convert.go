package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

const analyticsMaxObjectDepth = 2

type convertedField struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Required      bool     `json:"required,omitempty"`
	RefEntityType string   `json:"ref_entity_type,omitempty"`
	EnumValues    []string `json:"enum_values,omitempty"`
}

type convertedSchema struct {
	EventName   string           `json:"event_name"`
	Description string           `json:"description,omitempty"`
	Enabled     bool             `json:"enabled"`
	Fields      []convertedField `json:"fields"`
}

type convertedReference struct {
	EntityType string         `json:"entity_type"`
	EntityID   string         `json:"entity_id"`
	Name       string         `json:"name"`
	Category   string         `json:"category,omitempty"`
	ImageURL   string         `json:"image_url,omitempty"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

func objectDepth(v any, depth int) int {
	switch x := v.(type) {
	case map[string]any:
		best := depth + 1
		for _, child := range x {
			if d := objectDepth(child, depth+1); d > best {
				best = d
			}
		}
		return best
	case []any:
		best := depth + 1
		for _, child := range x {
			if d := objectDepth(child, depth+1); d > best {
				best = d
			}
		}
		return best
	default:
		return depth
	}
}

func flattenMapToDepth2(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		switch sub := v.(type) {
		case map[string]any:
			flat := make(map[string]any)
			var walk func(prefix string, m map[string]any)
			walk = func(prefix string, m map[string]any) {
				for ck, cv := range m {
					key := ck
					if prefix != "" {
						key = prefix + "_" + ck
					}
					if nested, ok := cv.(map[string]any); ok {
						walk(key, nested)
					} else {
						flat[key] = cv
					}
				}
			}
			walk("", sub)
			out[k] = flat
		default:
			out[k] = v
		}
	}
	return out
}

func inferFieldType(v any) string {
	switch x := v.(type) {
	case bool:
		return "bool"
	case int, int64, int32:
		return "int"
	case float64:
		if x == float64(int64(x)) {
			return "int"
		}
		return "float"
	case string:
		s := strings.TrimSpace(x)
		if s == "true" || s == "false" {
			return "bool"
		}
		if _, err := strconv.ParseInt(s, 10, 64); err == nil {
			return "int"
		}
		if _, err := strconv.ParseFloat(s, 64); err == nil {
			return "float"
		}
		return "string"
	default:
		return "string"
	}
}

func detectFormat(path, explicit string) string {
	if explicit != "" && explicit != "auto" {
		return strings.ToLower(explicit)
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".json":
		return "json"
	case ".yml", ".yaml":
		return "yaml"
	case ".csv":
		return "csv"
	case ".tsv":
		return "tsv"
	case ".ini", ".cfg":
		return "ini"
	case ".toml":
		return "toml"
	default:
		return "json"
	}
}

func parseRecordsFromBytes(raw []byte, format string) ([]map[string]any, error) {
	switch format {
	case "json":
		var arr []map[string]any
		if err := json.Unmarshal(raw, &arr); err == nil {
			return arr, nil
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("parse json: %w", err)
		}
		return expandObjectRecords(obj), nil
	case "yaml", "yml":
		var arr []map[string]any
		if err := yaml.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
			return arr, nil
		}
		var obj map[string]any
		if err := yaml.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("parse yaml: %w", err)
		}
		return expandObjectRecords(obj), nil
	case "csv", "tsv":
		r := csv.NewReader(bytes.NewReader(raw))
		if format == "tsv" {
			r.Comma = '\t'
		}
		rows, err := r.ReadAll()
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", format, err)
		}
		if len(rows) < 2 {
			return nil, fmt.Errorf("%s requires a header row and at least one data row", format)
		}
		headers := rows[0]
		out := make([]map[string]any, 0, len(rows)-1)
		for _, row := range rows[1:] {
			rec := make(map[string]any, len(headers))
			for i, h := range headers {
				if i < len(row) {
					rec[strings.TrimSpace(h)] = strings.TrimSpace(row[i])
				}
			}
			out = append(out, rec)
		}
		return out, nil
	case "ini", "cfg", "toml":
		return parseSectionedKV(raw)
	default:
		return nil, fmt.Errorf("unsupported format %q", format)
	}
}

func expandObjectRecords(obj map[string]any) []map[string]any {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		if m, ok := obj[k].(map[string]any); ok {
			rec := make(map[string]any, len(m)+1)
			rec["id"] = k
			for mk, mv := range m {
				rec[mk] = mv
			}
			out = append(out, rec)
		}
	}
	if len(out) == 0 && len(obj) > 0 {
		return []map[string]any{obj}
	}
	return out
}

func parseSectionedKV(raw []byte) ([]map[string]any, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	var out []map[string]any
	var cur map[string]any
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "["), "]"))
			cur = map[string]any{"id": sec}
			out = append(out, cur)
			continue
		}
		idx := strings.Index(line, "=")
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.Trim(strings.TrimSpace(line[idx+1:]), `"'`)
		if cur == nil {
			cur = map[string]any{}
			out = append(out, cur)
		}
		cur[k] = v
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func convertRecordsToReferences(records []map[string]any, entityType, idField, nameField, imageField, categoryField string, flatten bool) ([]convertedReference, []nameChange, error) {
	if entityType == "" {
		entityType = "item"
	}
	names := nameLog{}
	entityType, err := names.allowed("entity type", entityType, false)
	if err != nil {
		return nil, nil, err
	}
	out := make([]convertedReference, 0, len(records))
	for i, rec := range records {
		idVal := strings.TrimSpace(fmt.Sprint(rec[idField]))
		if idVal == "" || idVal == "<nil>" {
			return nil, nil, fmt.Errorf("record %d missing %q", i, idField)
		}
		nameVal := strings.TrimSpace(fmt.Sprint(rec[nameField]))
		if nameVal == "" || nameVal == "<nil>" {
			nameVal = idVal
		}
		attrs := make(map[string]any)
		for k, v := range rec {
			if k == idField || k == nameField || k == imageField || k == categoryField {
				continue
			}
			attrs[k] = v
		}
		if objectDepth(attrs, 0) > analyticsMaxObjectDepth {
			if !flatten {
				return nil, nil, fmt.Errorf("record %d (%s) attributes exceed maximum object depth of %d (use --flatten to flatten)", i, idVal, analyticsMaxObjectDepth)
			}
			attrs = flattenMapToDepth2(attrs)
		}
		img := ""
		if v, ok := rec[imageField]; ok && v != nil {
			img = strings.TrimSpace(fmt.Sprint(v))
		}
		cat := ""
		if v, ok := rec[categoryField]; ok && v != nil {
			cat = strings.TrimSpace(fmt.Sprint(v))
		}
		out = append(out, convertedReference{
			EntityType: entityType,
			EntityID:   idVal,
			Name:       nameVal,
			Category:   cat,
			ImageURL:   img,
			Attributes: attrs,
		})
	}
	return out, names.changes, nil
}

func convertRecordsToSchemas(records []map[string]any, flatten bool) ([]convertedSchema, []nameChange, error) {
	names := nameLog{}
	byEvent := map[string]map[string]string{}
	source := map[string]string{}
	for i, rec := range records {
		if objectDepth(rec, 0) > analyticsMaxObjectDepth {
			if !flatten {
				return nil, nil, fmt.Errorf("record %d exceeds maximum object depth of %d (use --flatten to flatten)", i, analyticsMaxObjectDepth)
			}
			rec = flattenMapToDepth2(rec)
		}
		evName := fmt.Sprint(rec["event"])
		if strings.TrimSpace(evName) == "" || evName == "<nil>" {
			evName = fmt.Sprint(rec["event_name"])
		}
		if strings.TrimSpace(evName) == "" || evName == "<nil>" {
			where := fmt.Sprintf("record %d", i)
			if id := strings.TrimSpace(fmt.Sprint(rec["id"])); id != "" && id != "<nil>" {
				where = fmt.Sprintf("record %q", id)
			}
			return nil, nil, fmt.Errorf("%s has no event name: give it an \"event\" key, such as {\"event\": \"level_done\", \"score\": 5}", where)
		}
		rawEvent := evName
		evName, err := names.allowed("event", rawEvent, false)
		if err != nil {
			return nil, nil, fmt.Errorf("record %d: %w", i, err)
		}
		// The service stores event names in lowercase, so case alone does not
		// make two events.
		if was, ok := source[evName]; ok && !strings.EqualFold(was, strings.TrimSpace(rawEvent)) {
			return nil, nil, fmt.Errorf("events %q and %q both become %q; rename one", was, rawEvent, evName)
		}
		source[evName] = strings.TrimSpace(rawEvent)
		if byEvent[evName] == nil {
			byEvent[evName] = map[string]string{}
		}
		for k, v := range rec {
			if k == "event" || k == "event_name" {
				continue
			}
			if _, exists := byEvent[evName][k]; !exists {
				byEvent[evName][k] = inferFieldType(v)
			}
		}
	}
	if len(byEvent) == 0 {
		return nil, nil, fmt.Errorf("the file holds no events")
	}
	events := make([]string, 0, len(byEvent))
	for n := range byEvent {
		events = append(events, n)
	}
	sort.Strings(events)
	out := make([]convertedSchema, 0, len(events))
	for _, n := range events {
		fNames := make([]string, 0, len(byEvent[n]))
		for fk := range byEvent[n] {
			fNames = append(fNames, fk)
		}
		sort.Strings(fNames)
		fields := make([]convertedField, 0, len(fNames))
		from := map[string]string{}
		for _, fk := range fNames {
			name, err := names.allowed("field of "+n, fk, true)
			if err != nil {
				return nil, nil, err
			}
			if was, ok := from[name]; ok {
				return nil, nil, fmt.Errorf("fields %q and %q of event %q both become %q; rename one", was, fk, n, name)
			}
			from[name] = fk
			fields = append(fields, convertedField{Name: name, Type: byEvent[n][fk]})
		}
		out = append(out, convertedSchema{EventName: n, Enabled: true, Fields: fields})
	}
	return out, names.changes, nil
}

func init() {
	var inPath, outPath, format, mode, entityType, idField, nameField, imageField, categoryField string
	var flatten, dryRun, allowRemove bool

	convertRecords := func(cmd *cobra.Command, recs []map[string]any) (map[string]any, error) {
		var changes []nameChange
		var payload map[string]any
		switch mode {
		case "schema":
			schemas, c, err := convertRecordsToSchemas(recs, flatten)
			if err != nil {
				return nil, err
			}
			changes, payload = c, map[string]any{"schemas": schemas}
		case "references":
			refs, c, err := convertRecordsToReferences(recs, entityType, idField, nameField, imageField, categoryField, flatten)
			if err != nil {
				return nil, err
			}
			changes, payload = c, map[string]any{"references": refs}
		default:
			return nil, usageErrorf("--mode is references or schema")
		}
		// On stderr, because stdout may be the manifest.
		for _, c := range changes {
			fmt.Fprintf(cmd.ErrOrStderr(), "Renamed %s %s to %s\n", termSafe(c.Kind), termSafe(strconv.Quote(c.From)), c.To)
		}
		if mode == "schema" && len(changes) > 0 {
			fmt.Fprintln(cmd.ErrOrStderr(), "Your game has to send the new names")
		}
		return payload, nil
	}

	analyticsRootCmd := &cobra.Command{
		Use:   "analytics",
		Short: "Ask for numbers of your game, and check, generate, convert and sync event schemas and references",
	}

	convertCmd := &cobra.Command{
		Use:   "convert",
		Short: "Convert JSON, YAML, CSV, TSV, INI, or TOML into Blazium Games analytics schemas or references",
		RunE: func(cmd *cobra.Command, args []string) error {
			if inPath == "" {
				return fmt.Errorf("--in is required")
			}
			raw, err := os.ReadFile(inPath)
			if err != nil {
				return err
			}
			recs, err := parseRecordsFromBytes(raw, detectFormat(inPath, format))
			if err != nil {
				return err
			}
			payload, err := convertRecords(cmd, recs)
			if err != nil {
				return err
			}
			encoded, err := json.MarshalIndent(payload, "", "  ")
			if err != nil {
				return err
			}
			if outPath == "" || dryRun {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(encoded))
				return nil
			}
			return os.WriteFile(outPath, encoded, 0o644)
		},
	}
	convertCmd.Flags().StringVar(&inPath, "in", "", "Input file path (JSON, YAML, CSV, TSV, INI, TOML)")
	convertCmd.Flags().StringVar(&outPath, "out", "", "Output JSON manifest path (defaults to stdout)")
	convertCmd.Flags().StringVar(&format, "format", "auto", "Input format: auto|json|yaml|csv|tsv|ini|toml")
	convertCmd.Flags().StringVar(&mode, "mode", "references", "Conversion mode: references|schema")
	convertCmd.Flags().StringVar(&entityType, "entity-type", "item", "Reference entity_type (e.g. item, level, weapon)")
	convertCmd.Flags().StringVar(&idField, "id-field", "id", "Column/key holding entity_id")
	convertCmd.Flags().StringVar(&nameField, "name-field", "name", "Column/key holding display name")
	convertCmd.Flags().StringVar(&imageField, "image-field", "image_url", "Column/key holding image_url")
	convertCmd.Flags().StringVar(&categoryField, "category-field", "category", "Column/key holding category")
	convertCmd.Flags().BoolVar(&flatten, "flatten", false, "Flatten nested objects deeper than depth 2 instead of failing")
	convertCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print converted output without writing --out")

	syncCmd := &cobra.Command{
		Use:   "sync",
		Short: "Sync analytics schemas or references to Blazium Games (reads BLAZIUM_BEARER_TOKEN from env)",
		Long: `Send analytics schemas or references to a game.

References are added or updated, in as many requests as the list needs. Every
request is checked before the first one is saved. Schemas replace the whole list:
the events that would be added, changed and removed are shown first, and nothing
is removed without --allow-remove.

A deploy key cannot do this. Set BLAZIUM_BEARER_TOKEN to a developer login token
or to an API key with the mcp:write scope, and name the game with --game or
BLAZIUM_GAME_UID.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if inPath == "" {
				return usageErrorf("--in is required")
			}
			client, game, err := accountClient(cmd, "analytics sync", analyticsWriteScope)
			if err != nil {
				return err
			}
			raw, err := os.ReadFile(inPath)
			if err != nil {
				return err
			}
			body, ok, err := readManifest(raw)
			if err != nil {
				return err
			}
			if _, schemas := body["schemas"]; ok && mode == "schema" && !schemas {
				return usageErrorf("%s holds references, not schemas: leave out --mode schema", inPath)
			}
			if !ok {
				recs, err := parseRecordsFromBytes(raw, detectFormat(inPath, format))
				if err != nil {
					return err
				}
				if body, err = convertRecords(cmd, recs); err != nil {
					return err
				}
			}
			return signInHint(syncAnalytics(client, game, body, dryRun, allowRemove), "analytics sync", analyticsWriteScope)
		},
	}
	syncCmd.Flags().StringVar(&inPath, "in", "", "Manifest or raw JSON/YAML/CSV/TSV/INI/TOML path")
	syncCmd.Flags().String("api-url", "", "Older name of --url")
	syncCmd.Flags().StringVar(&format, "format", "auto", "Input format: auto|json|yaml|csv|tsv|ini|toml")
	syncCmd.Flags().StringVar(&mode, "mode", "references", "Sync mode: references|schema")
	syncCmd.Flags().StringVar(&entityType, "entity-type", "item", "Reference entity_type")
	syncCmd.Flags().StringVar(&idField, "id-field", "id", "Column/key holding entity_id")
	syncCmd.Flags().StringVar(&nameField, "name-field", "name", "Column/key holding display name")
	syncCmd.Flags().StringVar(&imageField, "image-field", "image_url", "Column/key holding image_url")
	syncCmd.Flags().StringVar(&categoryField, "category-field", "category", "Column/key holding category")
	syncCmd.Flags().BoolVar(&flatten, "flatten", false, "Flatten nested objects deeper than depth 2")
	syncCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would change and check the plan's data limit without saving")
	syncCmd.Flags().BoolVar(&allowRemove, "allow-remove", false, "Allow a schema sync to remove event definitions that the file leaves out")

	analyticsRootCmd.AddCommand(convertCmd, syncCmd, newAnalyticsCheckCmd(), newAnalyticsCodegenCmd(),
		newAnalyticsQueryCmd(), newAnalyticsExportCmd(), newAnalyticsMetricsCmd(), newAnalyticsLiveCmd(), newAnalyticsFunnelsCmd())
	rootCmd.AddCommand(analyticsRootCmd)
}
