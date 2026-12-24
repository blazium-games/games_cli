package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type panicTransport struct{}

func (panicTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected network request to " + req.URL.String())
}

func withNoNetwork(t *testing.T) {
	t.Helper()
	prev := http.DefaultTransport
	http.DefaultTransport = panicTransport{}
	t.Cleanup(func() { http.DefaultTransport = prev })
}

func TestAnalyticsCheckPassesForBuiltinsAndRegisteredSchemas(t *testing.T) {
	withNoNetwork(t)
	dir := t.TempDir()

	// Local custom schema file auto-discovered as analytics.json.
	schemaJSON := `{
  "schemas": [
    {
      "event_name": "boss_killed",
      "description": "Recorded when a boss is defeated.",
      "enabled": true,
      "fields": [
        {"name": "boss_id", "type": "string", "required": true},
        {"name": "seconds", "type": "float"}
      ]
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(dir, "analytics.json"), []byte(schemaJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// GDScript with built-in, custom, commented-out typo, and declaration.
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	gd := `extends Node

func record_event(event_name: String) -> void:
	pass

func _on_boss_defeated() -> void:
	# Analytics.track("typo_in_comment")
	Analytics.track("level_complete", {"level": "forest_1", "score": 1200})
	blazium.queue_event("boss_killed", {"boss_id": "dragon_01"})
	blazium.record_standard_batch("1.0.0", ["session_start", "boot_ok"])
`
	if err := os.WriteFile(filepath.Join(dir, "scripts", "game.gd"), []byte(gd), 0o644); err != nil {
		t.Fatal(err)
	}

	// C#, C++, TypeScript, and Luau files with valid events.
	cs := `using Blazium;
public class Shop {
    // BlaziumUser.RecordEvent("ignored_in_comment");
    public void Buy() {
        BlaziumUser.RecordEvent("purchase");
        BlaziumGameServer.RecordEvent("key", "uid", "boss_killed");
    }
}
`
	if err := os.WriteFile(filepath.Join(dir, "scripts", "Shop.cs"), []byte(cs), 0o644); err != nil {
		t.Fatal(err)
	}
	cpp := `void on_ad() {
    /* Analytics::get_singleton()->track("ignored_block_comment"); */
    Analytics::get_singleton()->track("ad_event");
    UBlaziumAnalytics::TrackEvent(TEXT("error_event"));
}
`
	if err := os.WriteFile(filepath.Join(dir, "scripts", "ads.cpp"), []byte(cpp), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := `export function finishTutorial(blazium: any) {
  blazium.trackEvent("tutorial_step", { step: 1, completed: true });
  blazium.recordEvent('ui_action', { name: 'play_btn' });
}
`
	if err := os.WriteFile(filepath.Join(dir, "scripts", "web.ts"), []byte(ts), 0o644); err != nil {
		t.Fatal(err)
	}
	luau := `-- Analytics:track("ignored_lua_comment")
Analytics:track("currency_earned", { currency = "gold", amount = 50 })
`
	if err := os.WriteFile(filepath.Join(dir, "scripts", "economy.luau"), []byte(luau), 0o644); err != nil {
		t.Fatal(err)
	}

	// Internal plugin directory should be skipped cleanly.
	if err := os.MkdirAll(filepath.Join(dir, "addons", "blazium_games"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "addons", "blazium_games", "blazium_games.gd"), []byte(`func helper(): Analytics.track("internal_ignored")`), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := scanAnalyticsProject(dir, nil, true)
	if err != nil {
		t.Fatalf("scanAnalyticsProject: %v", err)
	}
	if !report.OK {
		t.Fatalf("expected clean report, got unregistered=%+v", report.Unregistered)
	}
	if report.FilesScanned != 5 {
		t.Fatalf("expected 5 scanned files, got %d", report.FilesScanned)
	}
	if len(report.Calls) != 11 {
		t.Fatalf("expected 11 event calls, got %d: %+v", len(report.Calls), report.Calls)
	}
	if len(report.Unregistered) != 0 {
		t.Fatalf("expected 0 unregistered calls, got %+v", report.Unregistered)
	}
}

func TestAnalyticsCheckFailsOnMisspelledEventWithFileLineAndSuggestion(t *testing.T) {
	withNoNetwork(t)
	dir := t.TempDir()

	schemaJSON := `{"schemas":[{"event_name":"boss_killed","enabled":true,"fields":[{"name":"boss_id","type":"string","required":true}]}]}`
	if err := os.WriteFile(filepath.Join(dir, ".blazium-analytics.json"), []byte(schemaJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	gd := `extends Node

func on_victory() -> void:
	Analytics.track("level_complete", {"level": "1"})

func on_mistake() -> void:
	Analytics.track("levl_complete", {"level": "2"})
	blazium.record_event("boss_kiled", {"boss_id": "slime"})
`
	if err := os.WriteFile(filepath.Join(dir, "scripts", "player.gd"), []byte(gd), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := newAnalyticsCheckCmd()
	var outBuf, errBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"--dir", dir})

	prevJSON := jsonOutput
	jsonOutput = false
	defer func() { jsonOutput = prevJSON }()

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected analytics check to fail on misspelled events")
	}
	if code := exitCode(err); code != exitUsage {
		t.Fatalf("expected exit code %d, got %d", exitUsage, code)
	}
	errText := errBuf.String()
	if !strings.Contains(errText, `scripts/player.gd:7: unregistered analytics event "levl_complete" (did you mean "level_complete"?)`) {
		t.Fatalf("missing line 7 suggestion in stderr:\n%s", errText)
	}
	if !strings.Contains(errText, `scripts/player.gd:8: unregistered analytics event "boss_kiled" (did you mean "boss_killed"?)`) {
		t.Fatalf("missing line 8 suggestion in stderr:\n%s", errText)
	}
}

func TestAnalyticsCheckJSONAndStrictDynamicAndNoBuiltins(t *testing.T) {
	withNoNetwork(t)
	dir := t.TempDir()

	gd := `extends Node
func send_dynamic(ev_name: String) -> void:
	Analytics.track(ev_name, {})
	Analytics.track("level_start", {"level": "1"})
`
	if err := os.WriteFile(filepath.Join(dir, "dyn.gd"), []byte(gd), 0o644); err != nil {
		t.Fatal(err)
	}

	// Default allows dynamic (as warning) and built-ins -> passes.
	report, err := scanAnalyticsProject(dir, nil, true)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if !report.OK || len(report.DynamicCalls) != 1 || len(report.Unregistered) != 0 {
		t.Fatalf("unexpected default report: %+v", report)
	}

	// --no-builtins flags level_start as unregistered.
	reportNoBuiltin, err := scanAnalyticsProject(dir, nil, false)
	if err != nil {
		t.Fatalf("scan no builtins: %v", err)
	}
	if reportNoBuiltin.OK || len(reportNoBuiltin.Unregistered) != 1 || reportNoBuiltin.Unregistered[0].Event != "level_start" {
		t.Fatalf("expected level_start flagged when --no-builtins, got %+v", reportNoBuiltin.Unregistered)
	}

	// --strict-dynamic with --json returns structuredUsageError with report details.
	prevJSON := jsonOutput
	prevStdout := stdout
	var jsonOut bytes.Buffer
	jsonOutput = true
	stdout = &jsonOut
	defer func() {
		jsonOutput = prevJSON
		stdout = prevStdout
	}()

	cmd := newAnalyticsCheckCmd()
	cmd.SetArgs([]string{"--dir", dir, "--strict-dynamic"})
	err = cmd.Execute()
	if err == nil {
		t.Fatal("expected failure with --strict-dynamic")
	}
	emitError(err)

	var parsed map[string]any
	if jerr := json.Unmarshal(jsonOut.Bytes(), &parsed); jerr != nil {
		t.Fatalf("invalid JSON error output: %v\n%s", jerr, jsonOut.String())
	}
	if ok, _ := parsed["ok"].(bool); ok {
		t.Fatalf("expected ok=false in JSON output: %v", parsed)
	}
	if _, hasReport := parsed["report"]; !hasReport {
		t.Fatalf("expected report payload in JSON output: %v", parsed)
	}
}

func TestAnalyticsCodegenAllFourLanguages(t *testing.T) {
	withNoNetwork(t)
	dir := t.TempDir()

	schemaPath := filepath.Join(dir, "custom_events.json")
	schemaJSON := `{
  "schemas": [
    {
      "event_name": "boss_killed",
      "description": "Fired when a boss dies.",
      "enabled": true,
      "fields": [
        {"name": "boss_id", "type": "string", "required": true},
        {"name": "class", "type": "enum", "required": true, "enum_values": ["warrior", "mage"]},
        {"name": "seconds", "type": "float"},
        {"name": "hardcore", "type": "bool"}
      ]
    }
  ]
}`
	if err := os.WriteFile(schemaPath, []byte(schemaJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		lang     string
		ext      string
		mustHave []string
	}{
		{
			lang: "gdscript",
			ext:  ".gd",
			mustHave: []string{
				"class_name BlaziumAnalyticsEvents",
				`const EVENT_LEVEL_COMPLETE := "level_complete"`,
				`const EVENT_BOSS_KILLED := "boss_killed"`,
				`const BOSS_KILLED_CLASS_WARRIOR := "warrior"`,
				"static func boss_killed(boss_id: String, class_value: String, seconds: Variant = null, hardcore: Variant = null, target: Object = null) -> void:",
				"static func level_complete(level: String,",
				"static func purchase(currency: String, amount: int, item_id: String,",
			},
		},
		{
			lang: "csharp",
			ext:  ".cs",
			mustHave: []string{
				"namespace Blazium.Analytics",
				"public static class BlaziumAnalyticsEvents",
				`public const string EventLevelComplete = "level_complete";`,
				`public const string EventBossKilled = "boss_killed";`,
				`public const string BossKilledClassMage = "mage";`,
				"public static Dictionary<string, object> BuildBossKilled(string bossId, string class_value, double? seconds = null, bool? hardcore = null)",
				"public static void TrackPurchase(string currency, long amount, string itemId,",
			},
		},
		{
			lang: "cpp",
			ext:  ".hpp",
			mustHave: []string{
				"#pragma once",
				"namespace blazium::analytics {",
				`inline constexpr const char *kEventLevelComplete = "level_complete";`,
				`inline constexpr const char *kEventBossKilled = "boss_killed";`,
				"struct BossKilledParams {",
				"std::string class_value{};",
				"std::optional<double> seconds;",
				"inline void track_boss_killed(const Emitter &emit, const BossKilledParams &p)",
				"inline void track_ad_event(const Emitter &emit, const AdEventParams &p)",
			},
		},
		{
			lang: "ts",
			ext:  ".ts",
			mustHave: []string{
				"export const ANALYTICS_EVENTS = {",
				`level_complete: "level_complete",`,
				`boss_killed: "boss_killed",`,
				`export type BossKilledClass = "warrior" | "mage";`,
				`export type AdEventAction = "request" | "loaded" | "shown" | "clicked" | "reward" | "failed";`,
				"export interface BossKilledEvent {",
				`"boss_id": string;`,
				`"seconds"?: number;`,
				"export function trackBossKilled(emit: AnalyticsEmitter, properties: BossKilledEvent): void",
			},
		},
	}

	prevJSON := jsonOutput
	jsonOutput = false
	defer func() { jsonOutput = prevJSON }()

	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			outFile := filepath.Join(dir, "gen_"+tc.lang+tc.ext)
			cmd := newAnalyticsCodegenCmd()
			cmd.SetArgs([]string{"--lang", tc.lang, "--in", schemaPath, "--out", outFile})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("codegen %s failed: %v", tc.lang, err)
			}
			raw, err := os.ReadFile(outFile)
			if err != nil {
				t.Fatalf("read generated %s: %v", tc.lang, err)
			}
			text := string(raw)
			for _, needle := range tc.mustHave {
				if !strings.Contains(text, needle) {
					t.Errorf("generated %s missing %q\n--- OUTPUT ---\n%s", tc.lang, needle, text)
				}
			}
		})
	}

	// Verify scanning the directory containing the generated files passes analytics check!
	report, err := scanAnalyticsProject(dir, []string{schemaPath}, true)
	if err != nil {
		t.Fatalf("scan generated dir: %v", err)
	}
	if !report.OK {
		t.Fatalf("generated code failed analytics check: unregistered=%+v", report.Unregistered)
	}
}
