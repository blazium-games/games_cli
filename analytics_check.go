package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// analyticsCall is one analytics event emission site found in a project script.
type analyticsCall struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Method     string `json:"method"`
	Event      string `json:"event,omitempty"`
	Expression string `json:"expression,omitempty"`
	Dynamic    bool   `json:"dynamic,omitempty"`
	Source     string `json:"source,omitempty"`     // "builtin", "lifecycle", "registered", "unregistered", "dynamic"
	Suggestion string `json:"suggestion,omitempty"` // closest registered/built-in event on mismatch
}

type analyticsCheckReport struct {
	OK               bool            `json:"ok"`
	Dir              string          `json:"dir"`
	FilesScanned     int             `json:"files_scanned"`
	SchemaFiles      []string        `json:"schema_files"`
	BuiltinEvents    []string        `json:"builtin_events"`
	RegisteredEvents []string        `json:"registered_events"`
	Calls            []analyticsCall `json:"calls"`
	Unregistered     []analyticsCall `json:"unregistered"`
	DynamicCalls     []analyticsCall `json:"dynamic_calls"`
}

var defaultSchemaFileCandidates = []string{
	".blazium-analytics.json",
	"analytics.json",
	"analytics_schemas.json",
	"blazium-analytics.json",
	"blazium_analytics.json",
	"analytics.yaml",
	"analytics.yml",
	".blazium-analytics.yaml",
	".blazium-analytics.yml",
	"progress.yml",
	"progress.yaml",
}

var analyticsScriptExtensions = map[string]string{
	".gd":   "gd",
	".cs":   "c",
	".cpp":  "c",
	".cc":   "c",
	".cxx":  "c",
	".h":    "c",
	".hpp":  "c",
	".ts":   "c",
	".tsx":  "c",
	".js":   "c",
	".jsx":  "c",
	".mjs":  "c",
	".cjs":  "c",
	".luau": "lua",
	".lua":  "lua",
}

var analyticsSkipDirs = map[string]bool{
	".git":         true,
	".godot":       true,
	".import":      true,
	".blazium":     true,
	"node_modules": true,
	"vendor":       true,
	"build":        true,
	"dist":         true,
	"bin":          true,
	"obj":          true,
	"Library":      true,
	"Temp":         true,
	"Intermediate": true,
	"Binaries":     true,
	"Saved":        true,
}

type callMatcher struct {
	re         *regexp.Regexp
	argIndex   int // 0-based argument index holding the event name
	arrayArg   bool
	methodName string
}

var analyticsCallMatchers = []callMatcher{
	// Engine Analytics singleton & SDK track calls (first arg).
	{re: regexp.MustCompile(`\b(?:Analytics|analytics|BlaziumAnalytics|blaziumAnalytics|blazium_analytics|Blazium|blazium)\s*(?:\.|->|:|::)\s*(?:get_singleton\s*\(\s*\)\s*->\s*)?(track|Track|track_event|trackEvent|TrackEvent)\s*\(`), argIndex: 0},
	// Standalone or receiver record_event / queue_event / track_event calls (first arg).
	{re: regexp.MustCompile(`(?:\.|->|:|\b)(record_event|queue_event|track_event|trackEvent|recordEvent|queueEvent|TrackEvent|QueueEvent|BlaziumAPI_RecordEvent)\s*\(`), argIndex: 0},
	// Server-side 3-arg helpers: server_record_event(server_key, user_uid, event_name)
	{re: regexp.MustCompile(`(?:\.|->|:|\b)(server_record_event|ServerRecordEvent|BlaziumGameServer_RecordEvent)\s*\(`), argIndex: 2},
	// BlaziumGameServer.RecordEvent(serverKey, userUid, name) vs BlaziumUser.RecordEvent(name)
	{re: regexp.MustCompile(`\bBlaziumGameServer\s*\.\s*(RecordEvent)\s*\(`), argIndex: 2, methodName: "BlaziumGameServer.RecordEvent"},
	{re: regexp.MustCompile(`(?:\.|->|\b)(RecordEvent)\s*\(`), argIndex: 0},
	// Standard launch helpers: record_standard_events(build_id, device, event_name)
	{re: regexp.MustCompile(`(?:\.|->|:|\b)(record_standard_events)\s*\(`), argIndex: 2},
	// Standard launch batch: record_standard_batch(build_id, ["session_start", ...])
	{re: regexp.MustCompile(`(?:\.|->|:|\b)(record_standard_batch)\s*\(`), argIndex: 1, arrayArg: true},
}

var declLinePrefixRe = regexp.MustCompile(`^\s*(?:static\s+)?(?:public|private|protected|internal|virtual|override|async|inline|extern|export)?\s*(?:static\s+)?(?:async\s+)?(?:func|function|def|void|bool|int|string|String|IntPtr|const\s+char|FString|Dictionary|Error|auto)\b`)

// loadAnalyticsEventDefs loads custom event definitions from a local JSON or YAML file.
// Never makes any network calls.
func loadAnalyticsEventDefs(path string) ([]analyticsEventDef, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var root any
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".yml" || ext == ".yaml" {
		if err := yaml.Unmarshal(raw, &root); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	} else {
		if err := json.Unmarshal(raw, &root); err != nil {
			// Fall back to YAML parser for JSON-with-comments / YAML-named files.
			if yerr := yaml.Unmarshal(raw, &root); yerr != nil {
				return nil, fmt.Errorf("parse %s: %w", path, err)
			}
		}
	}
	return extractEventDefsFromAny(root, path)
}

func extractEventDefsFromAny(root any, path string) ([]analyticsEventDef, error) {
	switch v := root.(type) {
	case []any:
		return parseSchemaList(v, path)
	case map[string]any:
		if list, ok := v["schemas"].([]any); ok {
			return parseSchemaList(list, path)
		}
		if list, ok := v["events"].([]any); ok {
			return parseSchemaList(list, path)
		}
		if m, ok := v["events"].(map[string]any); ok {
			return parseSchemaMap(m)
		}
		if list, ok := v["funnels"].([]any); ok {
			return parseSchemaList(list, path)
		}
		// progress.yml may have no events/funnels section; return empty cleanly when auto-discovered.
		if _, hasAch := v["achievements"]; hasAch {
			return nil, nil
		}
		if _, hasStats := v["stats"]; hasStats {
			return nil, nil
		}
		return nil, fmt.Errorf("%s does not contain a schemas, events, or funnels list", path)
	default:
		return nil, fmt.Errorf("%s must contain a JSON/YAML object or list of event definitions", path)
	}
}

func parseSchemaMap(m map[string]any) ([]analyticsEventDef, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]analyticsEventDef, 0, len(keys))
	for _, name := range keys {
		ev := analyticsEventDef{
			Name:    strings.ToLower(strings.TrimSpace(name)),
			Enabled: true,
		}
		if sub, ok := m[name].(map[string]any); ok {
			if desc, ok := sub["description"].(string); ok {
				ev.Description = desc
			}
			if en, ok := sub["enabled"].(bool); ok {
				ev.Enabled = en
			}
			if fl, ok := sub["fields"].([]any); ok {
				ev.Fields = parseFieldList(fl)
			}
		}
		if ev.Name != "" {
			out = append(out, ev)
		}
	}
	return out, nil
}

func parseSchemaList(list []any, path string) ([]analyticsEventDef, error) {
	out := make([]analyticsEventDef, 0, len(list))
	for i, item := range list {
		switch x := item.(type) {
		case string:
			name := strings.ToLower(strings.TrimSpace(x))
			if name != "" {
				out = append(out, analyticsEventDef{Name: name, Enabled: true})
			}
		case map[string]any:
			name := strings.ToLower(strings.TrimSpace(stringField(x, "event_name", "name", "event")))
			if name == "" {
				return nil, fmt.Errorf("%s entry %d is missing event_name/name", path, i)
			}
			ev := analyticsEventDef{
				Name:        name,
				Category:    strings.TrimSpace(stringField(x, "category")),
				Description: strings.TrimSpace(stringField(x, "description")),
				Enabled:     true,
			}
			if en, ok := x["enabled"].(bool); ok {
				ev.Enabled = en
			}
			if fl, ok := x["fields"].([]any); ok {
				ev.Fields = parseFieldList(fl)
			}
			out = append(out, ev)
		}
	}
	return out, nil
}

func parseFieldList(list []any) []analyticsFieldDef {
	fields := make([]analyticsFieldDef, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(stringField(m, "name"))
		if name == "" {
			continue
		}
		ft := strings.ToLower(strings.TrimSpace(stringField(m, "type")))
		if ft == "" {
			ft = "string"
		}
		req, _ := m["required"].(bool)
		var enums []string
		if evs, ok := m["enum_values"].([]any); ok {
			for _, e := range evs {
				if s := strings.TrimSpace(fmt.Sprint(e)); s != "" && s != "<nil>" {
					enums = append(enums, s)
				}
			}
		}
		fields = append(fields, analyticsFieldDef{
			Name:        name,
			Type:        ft,
			Required:    req,
			EnumValues:  enums,
			Format:      strings.TrimSpace(stringField(m, "format")),
			Description: strings.TrimSpace(stringField(m, "description")),
			RefEntity:   strings.TrimSpace(stringField(m, "ref_entity_type")),
		})
	}
	return fields
}

func stringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

// discoverSchemaFiles looks for standard local analytics definition files in dir.
func discoverSchemaFiles(dir string) []string {
	var found []string
	for _, name := range defaultSchemaFileCandidates {
		p := filepath.Join(dir, name)
		info, err := os.Lstat(p)
		if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		found = append(found, p)
	}
	return found
}

// scanAnalyticsProject walks dir locally and compares every analytics event call
// against built-in events and local registered schemas. Never performs network I/O.
func scanAnalyticsProject(dir string, schemaPaths []string, includeBuiltins bool) (*analyticsCheckReport, error) {
	absRoot, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, usageErrorf("%s is not a directory", dir)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		realRoot = absRoot
	}

	builtinSet := map[string]bool{}
	lifecycleSet := map[string]bool{}
	builtinNames := make([]string, 0, 14)
	if includeBuiltins {
		for _, ev := range builtinAnalyticsEvents() {
			builtinSet[ev.Name] = true
			builtinNames = append(builtinNames, ev.Name)
		}
		sort.Strings(builtinNames)
		for _, name := range standardLifecycleEvents {
			lifecycleSet[name] = true
		}
	}

	explicitSchemas := len(schemaPaths) > 0
	if !explicitSchemas {
		schemaPaths = discoverSchemaFiles(absRoot)
	}

	registeredSet := map[string]bool{}
	loadedFiles := make([]string, 0, len(schemaPaths))
	for _, sp := range schemaPaths {
		defs, err := loadAnalyticsEventDefs(sp)
		if err != nil {
			if explicitSchemas {
				return nil, err
			}
			continue
		}
		rel, rerr := filepath.Rel(absRoot, sp)
		if rerr != nil || strings.HasPrefix(rel, "..") {
			rel = sp
		}
		loadedFiles = append(loadedFiles, filepath.ToSlash(rel))
		for _, d := range defs {
			if d.Enabled {
				registeredSet[d.Name] = true
			}
		}
	}

	registeredNames := make([]string, 0, len(registeredSet))
	for name := range registeredSet {
		registeredNames = append(registeredNames, name)
	}
	sort.Strings(registeredNames)

	allKnown := make([]string, 0, len(builtinSet)+len(lifecycleSet)+len(registeredSet))
	seenKnown := map[string]bool{}
	for name := range builtinSet {
		seenKnown[name] = true
		allKnown = append(allKnown, name)
	}
	for name := range lifecycleSet {
		if !seenKnown[name] {
			seenKnown[name] = true
			allKnown = append(allKnown, name)
		}
	}
	for name := range registeredSet {
		if !seenKnown[name] {
			seenKnown[name] = true
			allKnown = append(allKnown, name)
		}
	}
	sort.Strings(allKnown)

	report := &analyticsCheckReport{
		OK:               true,
		Dir:              filepath.ToSlash(absRoot),
		SchemaFiles:      loadedFiles,
		BuiltinEvents:    builtinNames,
		RegisteredEvents: registeredNames,
		Calls:            []analyticsCall{},
		Unregistered:     []analyticsCall{},
		DynamicCalls:     []analyticsCall{},
	}

	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			// Refuse symlink escapes outside the project root.
			resolved, rerr := filepath.EvalSymlinks(path)
			if rerr != nil || !isWithinDir(realRoot, resolved) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() {
			name := d.Name()
			if path != absRoot && analyticsSkipDirs[name] {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(absRoot, path)
			slashed := filepath.ToSlash(rel)
			if slashed == "addons/blazium_games" || strings.HasPrefix(slashed, "addons/blazium_games/") {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		style, ok := analyticsScriptExtensions[ext]
		if !ok {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		rel, rerr := filepath.Rel(absRoot, path)
		if rerr != nil {
			rel = path
		}
		rel = filepath.ToSlash(rel)
		report.FilesScanned++

		calls := scanScriptSource(rel, string(raw), style)
		for _, c := range calls {
			if c.Dynamic {
				c.Source = "dynamic"
				report.Calls = append(report.Calls, c)
				report.DynamicCalls = append(report.DynamicCalls, c)
				continue
			}
			lower := strings.ToLower(c.Event)
			switch {
			case registeredSet[lower]:
				c.Source = "registered"
			case builtinSet[lower]:
				c.Source = "builtin"
			case lifecycleSet[lower]:
				c.Source = "lifecycle"
			default:
				c.Source = "unregistered"
				c.Suggestion = closestAnalyticsEvent(lower, allKnown)
				report.Unregistered = append(report.Unregistered, c)
				report.OK = false
			}
			report.Calls = append(report.Calls, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(report.Calls, func(i, j int) bool {
		if report.Calls[i].File != report.Calls[j].File {
			return report.Calls[i].File < report.Calls[j].File
		}
		return report.Calls[i].Line < report.Calls[j].Line
	})
	sort.Slice(report.Unregistered, func(i, j int) bool {
		if report.Unregistered[i].File != report.Unregistered[j].File {
			return report.Unregistered[i].File < report.Unregistered[j].File
		}
		return report.Unregistered[i].Line < report.Unregistered[j].Line
	})
	return report, nil
}

func isWithinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// scanScriptSource extracts analytics call sites with 1-based line numbers from a script.
func scanScriptSource(file, src, commentStyle string) []analyticsCall {
	cleaned := stripCommentsPreservingLines(src, commentStyle)
	lines := strings.Split(cleaned, "\n")
	var calls []analyticsCall

	for idx, line := range lines {
		lineNum := idx + 1
		if strings.TrimSpace(line) == "" {
			continue
		}
		// Skip function/method declarations so definitions aren't flagged as call sites.
		if declLinePrefixRe.MatchString(line) && !strings.Contains(line, "=") && !strings.Contains(line, "Analytics") {
			continue
		}
		// Skip generated helper signatures that forward a typed event parameter.
		if strings.Contains(line, "func _emit(") || strings.Contains(line, "function _emit(") {
			continue
		}

		matchedSpans := [][2]int{}
		for _, m := range analyticsCallMatchers {
			matches := m.re.FindAllStringSubmatchIndex(line, -1)
			for _, loc := range matches {
				start, end := loc[0], loc[1]
				if overlapsSpan(matchedSpans, start, end) {
					continue
				}
				// Check immediately before the match for declaration keywords like `func record_event(`.
				prefix := strings.TrimSpace(line[:start])
				if looksLikeDeclaration(prefix) {
					continue
				}
				matchedSpans = append(matchedSpans, [2]int{start, end})

				method := m.methodName
				if method == "" && len(loc) >= 4 {
					method = line[loc[2]:loc[3]]
				}
				argText := extractParenBody(lines, idx, end)
				args := splitTopLevelArgs(argText)
				if m.argIndex >= len(args) {
					continue
				}
				targetArg := strings.TrimSpace(args[m.argIndex])
				if targetArg == "" {
					continue
				}
				if m.arrayArg {
					items := extractArrayStrings(targetArg)
					for _, item := range items {
						if item.dynamic {
							calls = append(calls, analyticsCall{
								File:       file,
								Line:       lineNum,
								Method:     method,
								Expression: item.raw,
								Dynamic:    true,
							})
						} else {
							calls = append(calls, analyticsCall{
								File:   file,
								Line:   lineNum,
								Method: method,
								Event:  item.value,
							})
						}
					}
					continue
				}
				if val, ok := parseStringLiteral(targetArg); ok {
					calls = append(calls, analyticsCall{
						File:   file,
						Line:   lineNum,
						Method: method,
						Event:  val,
					})
				} else {
					calls = append(calls, analyticsCall{
						File:       file,
						Line:       lineNum,
						Method:     method,
						Expression: targetArg,
						Dynamic:    true,
					})
				}
			}
		}
	}
	return calls
}

func overlapsSpan(spans [][2]int, start, end int) bool {
	for _, s := range spans {
		if start < s[1] && end > s[0] {
			return true
		}
	}
	return false
}

func looksLikeDeclaration(prefix string) bool {
	if prefix == "" {
		return false
	}
	// Ends with a declaration keyword like "func", "function", "def", "void", "string", "IntPtr".
	for _, kw := range []string{"func", "function", "def", "void", "bool", "int", "string", "String", "IntPtr", "Error", "auto"} {
		if prefix == kw || strings.HasSuffix(prefix, " "+kw) || strings.HasSuffix(prefix, "\t"+kw) || strings.HasSuffix(prefix, "*"+kw) {
			return true
		}
	}
	return false
}

// extractParenBody returns the text inside the matching `(...)` starting right
// after the opening `(` at lines[startLine][startCol-1].
func extractParenBody(lines []string, startLine, startCol int) string {
	var b strings.Builder
	depth := 1
	inQuote := byte(0)
	escaped := false

	for li := startLine; li < len(lines) && li < startLine+20; li++ {
		s := lines[li]
		col := 0
		if li == startLine {
			col = startCol
		}
		for i := col; i < len(s); i++ {
			ch := s[i]
			if inQuote != 0 {
				b.WriteByte(ch)
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if ch == inQuote {
					inQuote = 0
				}
				continue
			}
			switch ch {
			case '"', '\'', '`':
				inQuote = ch
				b.WriteByte(ch)
			case '(':
				depth++
				b.WriteByte(ch)
			case ')':
				depth--
				if depth == 0 {
					return b.String()
				}
				b.WriteByte(ch)
			default:
				b.WriteByte(ch)
			}
		}
		b.WriteByte(' ')
	}
	return b.String()
}

func splitTopLevelArgs(s string) []string {
	var out []string
	var cur strings.Builder
	depthParen, depthBracket, depthBrace := 0, 0, 0
	inQuote := byte(0)
	escaped := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			cur.WriteByte(ch)
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'', '`':
			inQuote = ch
			cur.WriteByte(ch)
		case '(':
			depthParen++
			cur.WriteByte(ch)
		case ')':
			if depthParen > 0 {
				depthParen--
			}
			cur.WriteByte(ch)
		case '[':
			depthBracket++
			cur.WriteByte(ch)
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
			cur.WriteByte(ch)
		case '{':
			depthBrace++
			cur.WriteByte(ch)
		case '}':
			if depthBrace > 0 {
				depthBrace--
			}
			cur.WriteByte(ch)
		case ',':
			if depthParen == 0 && depthBracket == 0 && depthBrace == 0 {
				out = append(out, strings.TrimSpace(cur.String()))
				cur.Reset()
				continue
			}
			cur.WriteByte(ch)
		default:
			cur.WriteByte(ch)
		}
	}
	if tail := strings.TrimSpace(cur.String()); tail != "" || len(out) > 0 {
		out = append(out, tail)
	}
	return out
}

type arrayStringItem struct {
	value   string
	raw     string
	dynamic bool
}

func extractArrayStrings(expr string) []arrayStringItem {
	t := strings.TrimSpace(expr)
	if !strings.HasPrefix(t, "[") || !strings.HasSuffix(t, "]") {
		return []arrayStringItem{{raw: t, dynamic: true}}
	}
	inner := strings.TrimSpace(t[1 : len(t)-1])
	if inner == "" {
		return nil
	}
	parts := splitTopLevelArgs(inner)
	out := make([]arrayStringItem, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		if v, ok := parseStringLiteral(p); ok {
			out = append(out, arrayStringItem{value: v, raw: p})
		} else {
			out = append(out, arrayStringItem{raw: p, dynamic: true})
		}
	}
	return out
}

// parseStringLiteral parses "...", '...', `...`, TEXT("..."), StringName("..."), &"..."
// and rejects template interpolations like `${x}` or `$"{x}"`.
func parseStringLiteral(expr string) (string, bool) {
	t := strings.TrimSpace(expr)
	// Unwrap TEXT("..."), StringName("..."), FName(TEXT("...")), String("...")
	for _, wrapper := range []string{"TEXT(", "FName(", "StringName(", "String(", "std::string("} {
		if strings.HasPrefix(t, wrapper) && strings.HasSuffix(t, ")") {
			t = strings.TrimSpace(t[len(wrapper) : len(t)-1])
		}
	}
	// Godot StringName literal &"level_complete"
	if strings.HasPrefix(t, "&\"") || strings.HasPrefix(t, "&'") {
		t = t[1:]
	}
	// C# verbatim / raw / interpolated string prefixes
	interpolated := false
	if strings.HasPrefix(t, "$\"") || strings.HasPrefix(t, "$@\"") || strings.HasPrefix(t, "@$\"") {
		interpolated = true
		t = strings.TrimLeft(t, "$@")
	} else if strings.HasPrefix(t, "@\"") {
		t = t[1:]
	}
	if len(t) < 2 {
		return "", false
	}
	quote := t[0]
	if (quote != '"' && quote != '\'' && quote != '`') || t[len(t)-1] != quote {
		return "", false
	}
	inner := t[1 : len(t)-1]
	// Reject string concatenation or multiple literals on the same expression.
	escaped := false
	for i := 0; i < len(inner); i++ {
		if escaped {
			escaped = false
			continue
		}
		if inner[i] == '\\' {
			escaped = true
			continue
		}
		if inner[i] == quote {
			return "", false
		}
	}
	if quote == '`' && strings.Contains(inner, "${") {
		return "", false
	}
	if interpolated && strings.Contains(inner, "{") {
		return "", false
	}
	return inner, true
}

// stripCommentsPreservingLines removes line/block comments while keeping line counts intact.
func stripCommentsPreservingLines(src, style string) string {
	var b strings.Builder
	b.Grow(len(src))
	inQuote := byte(0)
	escaped := false
	inBlock := false
	i := 0
	for i < len(src) {
		ch := src[i]
		if inBlock {
			if ch == '\n' {
				b.WriteByte('\n')
				i++
				continue
			}
			if style == "c" && ch == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlock = false
				i += 2
				continue
			}
			if style == "lua" && ch == ']' && i+1 < len(src) && src[i+1] == ']' {
				inBlock = false
				i += 2
				continue
			}
			i++
			continue
		}
		if inQuote != 0 {
			b.WriteByte(ch)
			if escaped {
				escaped = false
				i++
				continue
			}
			if ch == '\\' {
				escaped = true
				i++
				continue
			}
			if ch == inQuote || ch == '\n' {
				inQuote = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			inQuote = ch
			b.WriteByte(ch)
			i++
			continue
		}
		if style == "gd" && ch == '#' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if style == "c" && ch == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				for i < len(src) && src[i] != '\n' {
					i++
				}
				continue
			}
			if src[i+1] == '*' {
				inBlock = true
				i += 2
				continue
			}
		}
		if style == "lua" && ch == '-' && i+1 < len(src) && src[i+1] == '-' {
			if i+3 < len(src) && src[i+2] == '[' && src[i+3] == '[' {
				inBlock = true
				i += 4
				continue
			}
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	cur := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		cur[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := cur[j-1] + 1
			sub := prev[j-1] + cost
			best := del
			if ins < best {
				best = ins
			}
			if sub < best {
				best = sub
			}
			cur[j] = best
		}
		prev, cur = cur, prev
	}
	return prev[lb]
}

func closestAnalyticsEvent(name string, candidates []string) string {
	best := ""
	bestDist := 999
	maxDist := 3
	if len(name) <= 4 {
		maxDist = 2
	} else if d := len(name) / 3; d > maxDist {
		maxDist = d
	}
	for _, c := range candidates {
		d := levenshtein(name, c)
		if d < bestDist && d <= maxDist {
			bestDist = d
			best = c
		}
	}
	return best
}

func newAnalyticsCheckCmd() *cobra.Command {
	var dir string
	var schemas []string
	var noBuiltins, strictDynamic bool

	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check project scripts locally for unregistered or misspelled analytics events",
		Long: `Scan local project scripts (.gd, .cs, .cpp, .h, .ts, .js, .luau, .lua) for
analytics event calls and compare each event name against Blazium Games'
built-in events and local schema definitions.

Nothing is sent over the network: your project code and events stay on this
machine. Exits with code 1 in CI when any unregistered event is found.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			report, err := scanAnalyticsProject(dir, schemas, !noBuiltins)
			if err != nil {
				return err
			}
			failed := len(report.Unregistered) > 0 || (strictDynamic && len(report.DynamicCalls) > 0)
			report.OK = !failed

			if jsonOutput {
				if !failed {
					return emit(report)
				}
				return &structuredUsageError{
					msg:     formatAnalyticsCheckFailure(report, strictDynamic),
					details: report,
				}
			}

			for _, u := range report.Unregistered {
				if u.Suggestion != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s:%d: unregistered analytics event %q (did you mean %q?)\n", termSafe(u.File), u.Line, termSafe(u.Event), termSafe(u.Suggestion))
				} else {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s:%d: unregistered analytics event %q\n", termSafe(u.File), u.Line, termSafe(u.Event))
				}
			}
			for _, d := range report.DynamicCalls {
				label := "warning"
				if strictDynamic {
					label = "error"
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "%s:%d: %s: dynamic analytics event expression %q\n", termSafe(d.File), d.Line, label, termSafe(d.Expression))
			}

			if failed {
				return usageErrorf("%s", formatAnalyticsCheckFailure(report, strictDynamic))
			}
			logf("Analytics check passed: %d calls across %d files (%d built-in, %d registered)\n",
				len(report.Calls), report.FilesScanned, len(report.BuiltinEvents), len(report.RegisteredEvents))
			return nil
		},
	}

	cmd.Flags().StringVar(&dir, "dir", ".", "Project directory to scan locally")
	cmd.Flags().StringSliceVar(&schemas, "schemas", nil, "Local schema definition file(s) (JSON/YAML); auto-detects analytics.json if omitted")
	cmd.Flags().BoolVar(&noBuiltins, "no-builtins", false, "Do not allow built-in game events unless also listed in --schemas")
	cmd.Flags().BoolVar(&strictDynamic, "strict-dynamic", false, "Fail when an analytics call uses a non-literal event name expression")
	return cmd
}

func formatAnalyticsCheckFailure(r *analyticsCheckReport, strictDynamic bool) string {
	parts := make([]string, 0, 2)
	if len(r.Unregistered) > 0 {
		parts = append(parts, fmt.Sprintf("found %d unregistered analytics event call(s)", len(r.Unregistered)))
	}
	if strictDynamic && len(r.DynamicCalls) > 0 {
		parts = append(parts, fmt.Sprintf("found %d dynamic analytics event call(s)", len(r.DynamicCalls)))
	}
	return "analytics check failed: " + strings.Join(parts, " and ")
}

type structuredUsageError struct {
	msg     string
	details any
}

func (e *structuredUsageError) Error() string { return e.msg }
