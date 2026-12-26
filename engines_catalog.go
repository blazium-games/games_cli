package main

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
)

// enginesJSON is a copy of games_player/engines/engines.json. games_player CI
// fails when the two files differ. games_cli does not import games_player.

//go:embed engines/engines.json
var enginesJSON []byte

type engineEntry struct {
	Engine  string `json:"engine"`
	Version string `json:"version"`
	Variant string `json:"variant"`
}

func publishedEngines() []engineEntry {
	var list []engineEntry
	if json.Unmarshal(enginesJSON, &list) != nil {
		return nil
	}
	return list
}

// enginePublished matches games_upload engineAllowed: the engine compare
// ignores case, the variant is exact, and the version matches or the catalog
// row is *.
func enginePublished(engine, version, variant string) bool {
	engine = strings.TrimSpace(engine)
	version = strings.TrimSpace(version)
	variant = strings.TrimSpace(variant)
	for _, e := range publishedEngines() {
		if strings.EqualFold(e.Engine, engine) && e.Variant == variant && (e.Version == version || e.Version == "*") {
			return true
		}
	}
	return false
}

// engineHasVariant reports whether any version of the engine has this variant.
func engineHasVariant(engine, variant string) bool {
	return slices.ContainsFunc(publishedEngines(), func(e engineEntry) bool {
		return strings.EqualFold(e.Engine, engine) && e.Variant == variant
	})
}

func webEngineList() string {
	seen := map[string]struct{}{}
	var names []string
	for _, e := range publishedEngines() {
		n := strings.ToLower(strings.TrimSpace(e.Engine))
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		names = append(names, n)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

func webEngineFlagHelp() string {
	return "Web player engine for an os=web upload. Published engines: " + webEngineList()
}

func webVersionFlagHelp() string {
	return `Published version of that web engine. A catalog version of * matches the version you ship. A plain HTML page uses "1"`
}

func webVariantFlagHelp() string {
	return "Published variant of that web engine. A plain HTML page uses custom. Phaser uses browser"
}
