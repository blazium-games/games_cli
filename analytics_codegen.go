package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
)

type codegenOptions struct {
	Lang            string
	ClassName       string
	Namespace       string
	IncludeBuiltins bool
}

func normalizeCodegenLang(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "gdscript", "gd":
		return "gdscript", nil
	case "csharp", "cs", "c#":
		return "csharp", nil
	case "cpp", "c++", "cxx":
		return "cpp", nil
	case "ts", "typescript":
		return "ts", nil
	default:
		return "", usageErrorf("unsupported --lang %q: choose gdscript, csharp, cpp, or ts", raw)
	}
}

// mergeCodegenEvents merges built-in events (if requested) and custom schemas
// deterministically, with custom schemas overriding built-ins of the same name.
func mergeCodegenEvents(custom []analyticsEventDef, includeBuiltins bool) []analyticsEventDef {
	byName := map[string]analyticsEventDef{}
	order := []string{}
	add := func(ev analyticsEventDef) {
		if !ev.Enabled || ev.Name == "" {
			return
		}
		if _, exists := byName[ev.Name]; !exists {
			order = append(order, ev.Name)
		}
		byName[ev.Name] = ev
	}
	if includeBuiltins {
		for _, ev := range builtinAnalyticsEvents() {
			add(ev)
		}
	}
	for _, ev := range custom {
		add(ev)
	}
	sort.Strings(order)
	out := make([]analyticsEventDef, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out
}

func generateAnalyticsCode(events []analyticsEventDef, opts codegenOptions) (string, error) {
	lang, err := normalizeCodegenLang(opts.Lang)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(opts.ClassName) == "" {
		opts.ClassName = "BlaziumAnalyticsEvents"
	}
	switch lang {
	case "gdscript":
		return renderGDScript(events, opts), nil
	case "csharp":
		return renderCSharp(events, opts), nil
	case "cpp":
		return renderCPP(events, opts), nil
	case "ts":
		return renderTypeScript(events, opts), nil
	default:
		return "", usageErrorf("unsupported --lang %q", opts.Lang)
	}
}

func identWords(s string) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	runes := []rune(s)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && i > 0 && unicode.IsLower(runes[i-1]) {
			flush()
		}
		cur.WriteRune(r)
	}
	flush()
	if len(words) == 0 {
		return []string{"value"}
	}
	return words
}

func toSnakeIdent(s string) string {
	out := strings.Join(identWords(s), "_")
	if out[0] >= '0' && out[0] <= '9' {
		return "n_" + out
	}
	return out
}

func toUpperSnakeIdent(s string) string {
	return strings.ToUpper(toSnakeIdent(s))
}

func toPascalIdent(s string) string {
	words := identWords(s)
	var b strings.Builder
	for _, w := range words {
		if w == "" {
			continue
		}
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		b.WriteString(string(r))
	}
	out := b.String()
	if out == "" || (out[0] >= '0' && out[0] <= '9') {
		return "N" + out
	}
	return out
}

func toCamelIdent(s string) string {
	words := identWords(s)
	var b strings.Builder
	for i, w := range words {
		if w == "" {
			continue
		}
		if i == 0 {
			b.WriteString(w)
			continue
		}
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		b.WriteString(string(r))
	}
	out := b.String()
	if out == "" || (out[0] >= '0' && out[0] <= '9') {
		return "n" + out
	}
	return out
}

func safeIdent(name string, reserved map[string]bool) string {
	if reserved[name] {
		return name + "_value"
	}
	return name
}

func orderedFields(fields []analyticsFieldDef) []analyticsFieldDef {
	req := make([]analyticsFieldDef, 0, len(fields))
	opt := make([]analyticsFieldDef, 0, len(fields))
	for _, f := range fields {
		if f.Required {
			req = append(req, f)
		} else {
			opt = append(opt, f)
		}
	}
	return append(req, opt...)
}

func sanitizeDocLine(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
}

// --- GDScript ---

var gdReserved = map[string]bool{
	"and": true, "as": true, "assert": true, "await": true, "break": true,
	"class": true, "class_name": true, "const": true, "continue": true,
	"elif": true, "else": true, "enum": true, "extends": true, "for": true,
	"func": true, "if": true, "in": true, "is": true, "match": true,
	"not": true, "or": true, "pass": true, "return": true, "self": true,
	"signal": true, "static": true, "super": true, "trait": true, "var": true,
	"void": true, "while": true, "yield": true, "true": true, "false": true, "null": true,
}

func gdType(f analyticsFieldDef) string {
	switch f.Type {
	case "int", "integer", "currency_cents":
		return "int"
	case "float", "number", "double":
		return "float"
	case "bool", "boolean":
		return "bool"
	default:
		return "String"
	}
}

func renderGDScript(events []analyticsEventDef, opts codegenOptions) string {
	var b strings.Builder
	b.WriteString("# Code generated by chauffeur analytics codegen. DO NOT EDIT.\n")
	b.WriteString("# Regenerate with: chauffeur analytics codegen --lang gdscript\n\n")
	fmt.Fprintf(&b, "class_name %s\n", opts.ClassName)
	b.WriteString("extends RefCounted\n\n")

	for _, ev := range events {
		fmt.Fprintf(&b, "const EVENT_%s := %q\n", toUpperSnakeIdent(ev.Name), ev.Name)
		for _, f := range ev.Fields {
			for _, v := range f.EnumValues {
				fmt.Fprintf(&b, "const %s_%s_%s := %q\n",
					toUpperSnakeIdent(ev.Name), toUpperSnakeIdent(f.Name), toUpperSnakeIdent(v), v)
			}
		}
	}
	b.WriteString("\n")
	b.WriteString("static func _emit(event_name: String, properties: Dictionary, target: Object = null) -> void:\n")
	b.WriteString("\tif target != null:\n")
	b.WriteString("\t\tif target.has_method(\"track\"):\n")
	b.WriteString("\t\t\ttarget.call(\"track\", event_name, properties)\n")
	b.WriteString("\t\t\treturn\n")
	b.WriteString("\t\tif target.has_method(\"queue_event\"):\n")
	b.WriteString("\t\t\ttarget.call(\"queue_event\", event_name, properties)\n")
	b.WriteString("\t\t\treturn\n")
	b.WriteString("\t\tif target.has_method(\"record_event\"):\n")
	b.WriteString("\t\t\ttarget.call(\"record_event\", event_name, properties)\n")
	b.WriteString("\t\t\treturn\n")
	b.WriteString("\tif Engine.has_singleton(\"Analytics\"):\n")
	b.WriteString("\t\tEngine.get_singleton(\"Analytics\").call(\"track\", event_name, properties)\n\n")

	for _, ev := range events {
		fn := safeIdent(toSnakeIdent(ev.Name), gdReserved)
		fields := orderedFields(ev.Fields)
		if ev.Description != "" {
			fmt.Fprintf(&b, "## %s\n", sanitizeDocLine(ev.Description))
		}
		var params []string
		for _, f := range fields {
			p := safeIdent(toSnakeIdent(f.Name), gdReserved)
			if f.Required {
				params = append(params, fmt.Sprintf("%s: %s", p, gdType(f)))
			} else {
				params = append(params, fmt.Sprintf("%s: Variant = null", p))
			}
		}
		params = append(params, "target: Object = null")
		fmt.Fprintf(&b, "static func %s(%s) -> void:\n", fn, strings.Join(params, ", "))
		b.WriteString("\tvar props: Dictionary = {}\n")
		for _, f := range fields {
			p := safeIdent(toSnakeIdent(f.Name), gdReserved)
			if f.Required {
				fmt.Fprintf(&b, "\tprops[%q] = %s\n", f.Name, p)
			} else {
				fmt.Fprintf(&b, "\tif %s != null:\n", p)
				fmt.Fprintf(&b, "\t\tprops[%q] = %s\n", f.Name, p)
			}
		}
		fmt.Fprintf(&b, "\t_emit(EVENT_%s, props, target)\n\n", toUpperSnakeIdent(ev.Name))
	}
	return b.String()
}

// --- C# ---

var csReserved = map[string]bool{
	"abstract": true, "as": true, "base": true, "bool": true, "break": true,
	"byte": true, "case": true, "catch": true, "char": true, "checked": true,
	"class": true, "const": true, "continue": true, "decimal": true, "default": true,
	"delegate": true, "do": true, "double": true, "else": true, "enum": true,
	"event": true, "explicit": true, "extern": true, "false": true, "finally": true,
	"fixed": true, "float": true, "for": true, "foreach": true, "goto": true,
	"if": true, "implicit": true, "in": true, "int": true, "interface": true,
	"internal": true, "is": true, "lock": true, "long": true, "namespace": true,
	"new": true, "null": true, "object": true, "operator": true, "out": true,
	"override": true, "params": true, "private": true, "protected": true, "public": true,
	"readonly": true, "ref": true, "return": true, "sbyte": true, "sealed": true,
	"short": true, "sizeof": true, "stackalloc": true, "static": true, "string": true,
	"struct": true, "switch": true, "this": true, "throw": true, "true": true,
	"try": true, "typeof": true, "uint": true, "ulong": true, "unchecked": true,
	"unsafe": true, "ushort": true, "using": true, "virtual": true, "void": true,
	"volatile": true, "while": true,
}

func csType(f analyticsFieldDef, nullable bool) string {
	switch f.Type {
	case "int", "integer", "currency_cents":
		if nullable {
			return "long?"
		}
		return "long"
	case "float", "number", "double":
		if nullable {
			return "double?"
		}
		return "double"
	case "bool", "boolean":
		if nullable {
			return "bool?"
		}
		return "bool"
	default:
		if nullable {
			return "string?"
		}
		return "string"
	}
}

func renderCSharp(events []analyticsEventDef, opts codegenOptions) string {
	ns := strings.TrimSpace(opts.Namespace)
	if ns == "" {
		ns = "Blazium.Analytics"
	}
	var b strings.Builder
	b.WriteString("// Code generated by chauffeur analytics codegen. DO NOT EDIT.\n")
	b.WriteString("// Regenerate with: chauffeur analytics codegen --lang csharp\n\n")
	b.WriteString("#nullable enable\n")
	b.WriteString("using System;\n")
	b.WriteString("using System.Collections.Generic;\n\n")
	fmt.Fprintf(&b, "namespace %s\n{\n", ns)
	fmt.Fprintf(&b, "    public static class %s\n    {\n", opts.ClassName)
	b.WriteString("        public static Action<string, Dictionary<string, object>>? Emitter { get; set; }\n\n")

	for _, ev := range events {
		fmt.Fprintf(&b, "        public const string Event%s = %q;\n", toPascalIdent(ev.Name), ev.Name)
		for _, f := range ev.Fields {
			if len(f.EnumValues) == 0 {
				continue
			}
			for _, v := range f.EnumValues {
				fmt.Fprintf(&b, "        public const string %s%s%s = %q;\n",
					toPascalIdent(ev.Name), toPascalIdent(f.Name), toPascalIdent(v), v)
			}
		}
	}
	b.WriteString("\n")

	for _, ev := range events {
		pascal := toPascalIdent(ev.Name)
		fields := orderedFields(ev.Fields)
		var params []string
		var callArgs []string
		for _, f := range fields {
			p := safeIdent(toCamelIdent(f.Name), csReserved)
			if f.Required {
				params = append(params, fmt.Sprintf("%s %s", csType(f, false), p))
			} else {
				params = append(params, fmt.Sprintf("%s %s = null", csType(f, true), p))
			}
			callArgs = append(callArgs, p)
		}

		if ev.Description != "" {
			fmt.Fprintf(&b, "        /// <summary>%s</summary>\n", sanitizeDocLine(ev.Description))
		}
		fmt.Fprintf(&b, "        public static Dictionary<string, object> Build%s(%s)\n        {\n", pascal, strings.Join(params, ", "))
		b.WriteString("            var props = new Dictionary<string, object>();\n")
		for _, f := range fields {
			p := safeIdent(toCamelIdent(f.Name), csReserved)
			if f.Required {
				fmt.Fprintf(&b, "            props[%q] = %s;\n", f.Name, p)
			} else if f.Type == "string" || f.Type == "enum" || f.Type == "" {
				fmt.Fprintf(&b, "            if (%s != null) props[%q] = %s;\n", p, f.Name, p)
			} else {
				fmt.Fprintf(&b, "            if (%s.HasValue) props[%q] = %s.Value;\n", p, f.Name, p)
			}
		}
		b.WriteString("            return props;\n        }\n\n")

		trackParams := append([]string{"Action<string, Dictionary<string, object>>? emit = null"}, params...)
		// Required parameters must precede optional parameters in C#.
		if len(fields) > 0 && fields[0].Required {
			trackParams = append(append([]string{}, params...), "Action<string, Dictionary<string, object>>? emit = null")
		}
		fmt.Fprintf(&b, "        public static void Track%s(%s)\n        {\n", pascal, strings.Join(trackParams, ", "))
		fmt.Fprintf(&b, "            var props = Build%s(%s);\n", pascal, strings.Join(callArgs, ", "))
		fmt.Fprintf(&b, "            (emit ?? Emitter)?.Invoke(Event%s, props);\n", pascal)
		b.WriteString("        }\n\n")
	}

	b.WriteString("    }\n}\n")
	return b.String()
}

// --- C++17 ---

var cppReserved = map[string]bool{
	"alignas": true, "alignof": true, "and": true, "asm": true, "auto": true,
	"bool": true, "break": true, "case": true, "catch": true, "char": true,
	"class": true, "const": true, "constexpr": true, "continue": true, "default": true,
	"delete": true, "do": true, "double": true, "else": true, "enum": true,
	"explicit": true, "export": true, "extern": true, "false": true, "float": true,
	"for": true, "friend": true, "goto": true, "if": true, "inline": true,
	"int": true, "long": true, "mutable": true, "namespace": true, "new": true,
	"noexcept": true, "not": true, "nullptr": true, "operator": true, "or": true,
	"private": true, "protected": true, "public": true, "register": true, "return": true,
	"short": true, "signed": true, "sizeof": true, "static": true, "struct": true,
	"switch": true, "template": true, "this": true, "throw": true, "true": true,
	"try": true, "typedef": true, "typeid": true, "typename": true, "union": true,
	"unsigned": true, "using": true, "virtual": true, "void": true, "volatile": true,
	"while": true,
}

func cppType(f analyticsFieldDef) string {
	switch f.Type {
	case "int", "integer", "currency_cents":
		return "int64_t"
	case "float", "number", "double":
		return "double"
	case "bool", "boolean":
		return "bool"
	default:
		return "std::string"
	}
}

func renderCPP(events []analyticsEventDef, opts codegenOptions) string {
	ns := strings.TrimSpace(opts.Namespace)
	if ns == "" {
		ns = "blazium::analytics"
	}
	var b strings.Builder
	b.WriteString("// Code generated by chauffeur analytics codegen. DO NOT EDIT.\n")
	b.WriteString("// Regenerate with: chauffeur analytics codegen --lang cpp\n\n")
	b.WriteString("#pragma once\n\n")
	b.WriteString("#include <cstdint>\n")
	b.WriteString("#include <functional>\n")
	b.WriteString("#include <optional>\n")
	b.WriteString("#include <string>\n")
	b.WriteString("#include <unordered_map>\n")
	b.WriteString("#include <variant>\n\n")
	fmt.Fprintf(&b, "namespace %s {\n\n", ns)
	b.WriteString("using FieldValue = std::variant<std::string, int64_t, double, bool>;\n")
	b.WriteString("using Properties = std::unordered_map<std::string, FieldValue>;\n")
	b.WriteString("using Emitter = std::function<void(const std::string &, const Properties &)>;\n\n")

	for _, ev := range events {
		fmt.Fprintf(&b, "inline constexpr const char *kEvent%s = %q;\n", toPascalIdent(ev.Name), ev.Name)
		for _, f := range ev.Fields {
			for _, v := range f.EnumValues {
				fmt.Fprintf(&b, "inline constexpr const char *k%s%s%s = %q;\n",
					toPascalIdent(ev.Name), toPascalIdent(f.Name), toPascalIdent(v), v)
			}
		}
	}
	b.WriteString("\n")

	for _, ev := range events {
		pascal := toPascalIdent(ev.Name)
		snake := safeIdent(toSnakeIdent(ev.Name), cppReserved)
		fields := orderedFields(ev.Fields)

		if ev.Description != "" {
			fmt.Fprintf(&b, "// %s\n", sanitizeDocLine(ev.Description))
		}
		fmt.Fprintf(&b, "struct %sParams {\n", pascal)
		for _, f := range fields {
			fn := safeIdent(toSnakeIdent(f.Name), cppReserved)
			t := cppType(f)
			if f.Required {
				fmt.Fprintf(&b, "    %s %s{};\n", t, fn)
			} else {
				fmt.Fprintf(&b, "    std::optional<%s> %s;\n", t, fn)
			}
		}
		b.WriteString("};\n\n")

		fmt.Fprintf(&b, "inline Properties build_%s(const %sParams &p) {\n", snake, pascal)
		b.WriteString("    Properties props;\n")
		for _, f := range fields {
			fn := safeIdent(toSnakeIdent(f.Name), cppReserved)
			if f.Required {
				fmt.Fprintf(&b, "    props[%q] = p.%s;\n", f.Name, fn)
			} else {
				fmt.Fprintf(&b, "    if (p.%s.has_value()) { props[%q] = *p.%s; }\n", fn, f.Name, fn)
			}
		}
		b.WriteString("    return props;\n}\n\n")

		fmt.Fprintf(&b, "inline void track_%s(const Emitter &emit, const %sParams &p) {\n", snake, pascal)
		fmt.Fprintf(&b, "    if (emit) { emit(kEvent%s, build_%s(p)); }\n", pascal, snake)
		b.WriteString("}\n\n")
	}

	fmt.Fprintf(&b, "} // namespace %s\n", ns)
	return b.String()
}

// --- TypeScript ---

func tsFieldType(evName string, f analyticsFieldDef) string {
	if len(f.EnumValues) > 0 {
		return toPascalIdent(evName) + toPascalIdent(f.Name)
	}
	switch f.Type {
	case "int", "integer", "currency_cents", "float", "number", "double":
		return "number"
	case "bool", "boolean":
		return "boolean"
	default:
		return "string"
	}
}

func renderTypeScript(events []analyticsEventDef, opts codegenOptions) string {
	var b strings.Builder
	b.WriteString("// Code generated by chauffeur analytics codegen. DO NOT EDIT.\n")
	b.WriteString("// Regenerate with: chauffeur analytics codegen --lang ts\n\n")
	b.WriteString("export type AnalyticsFieldValue = string | number | boolean;\n")
	b.WriteString("export type AnalyticsProperties = Record<string, AnalyticsFieldValue>;\n")
	b.WriteString("export type AnalyticsEmitter = (eventName: string, properties: AnalyticsProperties) => void;\n\n")

	b.WriteString("export const ANALYTICS_EVENTS = {\n")
	for _, ev := range events {
		fmt.Fprintf(&b, "  %s: %q,\n", toSnakeIdent(ev.Name), ev.Name)
	}
	b.WriteString("} as const;\n\n")
	b.WriteString("export type AnalyticsEventName = (typeof ANALYTICS_EVENTS)[keyof typeof ANALYTICS_EVENTS];\n\n")

	for _, ev := range events {
		for _, f := range ev.Fields {
			if len(f.EnumValues) == 0 {
				continue
			}
			quoted := make([]string, len(f.EnumValues))
			for i, v := range f.EnumValues {
				quoted[i] = fmt.Sprintf("%q", v)
			}
			fmt.Fprintf(&b, "export type %s%s = %s;\n",
				toPascalIdent(ev.Name), toPascalIdent(f.Name), strings.Join(quoted, " | "))
		}
	}
	b.WriteString("\n")

	for _, ev := range events {
		pascal := toPascalIdent(ev.Name)
		if ev.Description != "" {
			fmt.Fprintf(&b, "/** %s */\n", sanitizeDocLine(ev.Description))
		}
		fmt.Fprintf(&b, "export interface %sEvent {\n", pascal)
		for _, f := range orderedFields(ev.Fields) {
			opt := "?"
			if f.Required {
				opt = ""
			}
			fmt.Fprintf(&b, "  %q%s: %s;\n", f.Name, opt, tsFieldType(ev.Name, f))
		}
		b.WriteString("}\n\n")
	}

	b.WriteString("export interface AnalyticsEventMap {\n")
	for _, ev := range events {
		fmt.Fprintf(&b, "  %q: %sEvent;\n", ev.Name, toPascalIdent(ev.Name))
	}
	b.WriteString("}\n\n")

	b.WriteString("function stripUndefined(props: object): AnalyticsProperties {\n")
	b.WriteString("  const out: AnalyticsProperties = {};\n")
	b.WriteString("  for (const [k, v] of Object.entries(props)) {\n")
	b.WriteString("    if (v !== undefined) {\n")
	b.WriteString("      out[k] = v as AnalyticsFieldValue;\n")
	b.WriteString("    }\n")
	b.WriteString("  }\n")
	b.WriteString("  return out;\n")
	b.WriteString("}\n\n")

	b.WriteString("export function trackEvent<K extends keyof AnalyticsEventMap>(\n")
	b.WriteString("  emit: AnalyticsEmitter,\n")
	b.WriteString("  eventName: K,\n")
	b.WriteString("  properties: AnalyticsEventMap[K],\n")
	b.WriteString("): void {\n")
	b.WriteString("  emit(eventName, stripUndefined(properties));\n")
	b.WriteString("}\n\n")

	for _, ev := range events {
		pascal := toPascalIdent(ev.Name)
		fmt.Fprintf(&b, "export function track%s(emit: AnalyticsEmitter, properties: %sEvent): void {\n", pascal, pascal)
		fmt.Fprintf(&b, "  trackEvent(emit, %q, properties);\n", ev.Name)
		b.WriteString("}\n\n")
	}
	return b.String()
}

func newAnalyticsCodegenCmd() *cobra.Command {
	var lang, inPath, outPath, className, namespace string
	var includeBuiltins bool

	cmd := &cobra.Command{
		Use:   "codegen",
		Short: "Generate typed analytics event helpers for GDScript, C#, C++, or TypeScript",
		Long: `Generate strongly-typed analytics event constants and helper functions from
Blazium Games' built-in events and optional local schema definitions.

Runs completely offline; never sends project files over the network.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(lang) == "" {
				return usageErrorf("--lang is required (gdscript, csharp, cpp, or ts)")
			}
			var custom []analyticsEventDef
			if strings.TrimSpace(inPath) != "" {
				defs, err := loadAnalyticsEventDefs(inPath)
				if err != nil {
					return err
				}
				custom = defs
			}
			events := mergeCodegenEvents(custom, includeBuiltins)
			if len(events) == 0 {
				return usageErrorf("no enabled event definitions to generate code from")
			}
			code, err := generateAnalyticsCode(events, codegenOptions{
				Lang:            lang,
				ClassName:       className,
				Namespace:       namespace,
				IncludeBuiltins: includeBuiltins,
			})
			if err != nil {
				return err
			}
			if strings.TrimSpace(outPath) == "" {
				if jsonOutput {
					return emit(map[string]any{
						"ok":     true,
						"lang":   lang,
						"events": len(events),
						"code":   code,
					})
				}
				_, err = fmt.Fprint(cmd.OutOrStdout(), code)
				return err
			}
			if dir := filepath.Dir(outPath); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return err
				}
			}
			if err := os.WriteFile(outPath, []byte(code), 0o644); err != nil {
				return err
			}
			if jsonOutput {
				return emit(map[string]any{
					"ok":     true,
					"lang":   lang,
					"out":    outPath,
					"events": len(events),
				})
			}
			logf("Generated %s analytics helpers for %d events -> %s\n", lang, len(events), outPath)
			return nil
		},
	}

	cmd.Flags().StringVar(&lang, "lang", "", "Target language: gdscript, csharp, cpp, or ts (required)")
	cmd.Flags().StringVar(&inPath, "in", "", "Optional local schema definitions file (JSON/YAML)")
	cmd.Flags().StringVar(&outPath, "out", "", "Output file path (defaults to stdout)")
	cmd.Flags().StringVar(&className, "class", "BlaziumAnalyticsEvents", "Generated class name (GDScript/C#)")
	cmd.Flags().StringVar(&namespace, "namespace", "", "Generated namespace (C#/C++)")
	cmd.Flags().BoolVar(&includeBuiltins, "include-builtins", true, "Include the 14 built-in game events alongside custom definitions")
	_ = cmd.MarkFlagRequired("lang")
	return cmd
}
