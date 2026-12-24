package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"
)

// The limits of PUT /private/games/{game}/analytics/references. The service
// reads at most 2 MiB, so a batch stops well before that.
const (
	maxRefBatch         = 500
	maxRefBatchBytes    = 1536 << 10
	keyBodyBytes        = 8 << 10 // The most the service reads from an API key in one request.
	analyticsWriteScope = "mcp:write"
)

// analyticsName is what the service accepts for an event, a field and an
// entity type.
var analyticsName = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

type nameChange struct{ Kind, From, To string }

type nameLog struct {
	changes []nameChange
	seen    map[string]bool
}

// allowed returns the form of raw the service accepts and records a change.
// The service stores event names and entity types in lowercase, so those are
// only lowercased when that is enough. That keeps "LevelUp" as "levelup", the
// name earlier versions registered. split is for fields: playerLevel becomes
// player_level.
func (l *nameLog) allowed(kind, raw string, split bool) (string, error) {
	name := strings.TrimSpace(raw)
	if lower := strings.ToLower(name); !split && analyticsName.MatchString(lower) {
		name = lower
	} else if !analyticsName.MatchString(name) {
		name = snakeName(name)
	}
	if !analyticsName.MatchString(name) {
		return "", fmt.Errorf("%s name %q has no allowed form: use lowercase letters, digits, and _ . -, starting with a letter, at most 64 characters", kind, raw)
	}
	if key := kind + "\x00" + raw; name != raw && !l.seen[key] {
		if l.seen == nil {
			l.seen = map[string]bool{}
		}
		l.seen[key] = true
		l.changes = append(l.changes, nameChange{kind, raw, name})
	}
	return name, nil
}

// snakeName turns playerLevel into player_level and "HTTP Code" into http_code.
// It never shortens a name, and gives "" when a letter would be lost.
func snakeName(raw string) string {
	in := []rune(raw)
	var b strings.Builder
	for i, r := range in {
		switch {
		case r >= 'A' && r <= 'Z':
			if i > 0 && (isLowerOrDigit(in[i-1]) || (i+1 < len(in) && in[i+1] >= 'a' && in[i+1] <= 'z' && in[i-1] >= 'A' && in[i-1] <= 'Z')) {
				b.WriteByte('_')
			}
			b.WriteRune(r + 'a' - 'A')
		case isLowerOrDigit(r) || r == '_' || r == '.' || r == '-':
			b.WriteRune(r)
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			return ""
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_.-")
	if out != "" && out[0] >= '0' && out[0] <= '9' {
		out = "n_" + out
	}
	return out
}

func isLowerOrDigit(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') }

// readManifest reports whether raw is a manifest from convert. Any other JSON
// object is a data file to convert. A manifest without its list is refused:
// converting it would replace the game's schemas with made-up ones.
func readManifest(raw []byte) (map[string]any, bool, error) {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return nil, false, nil
	}
	found := false
	for _, key := range []string{"schemas", "references"} {
		list, ok := body[key]
		if !ok {
			continue
		}
		if _, ok := list.([]any); !ok {
			return nil, false, usageErrorf("%s in the manifest is not a list", key)
		}
		found = true
	}
	return body, found, nil
}

func syncAnalytics(c *Client, game string, body map[string]any, dryRun, allowRemove bool) error {
	if schemas, ok := body["schemas"]; ok {
		if _, both := body["references"]; both {
			return usageErrorf("the manifest has both schemas and references; sync them from two files")
		}
		return syncSchemas(c, gameSettingsPath(game, "analytics/schemas"), schemas, dryRun, allowRemove)
	}
	refs, err := refList(body["references"])
	if err != nil {
		return err
	}
	path := gameSettingsPath(game, "analytics/references")
	send := func(batch []json.RawMessage, dry bool) (map[string]any, error) {
		resp, err := putSettings(c, path, map[string]any{"references": batch, "dry_run": dry})
		if err != nil {
			return nil, err
		}
		return resp.Data, nil
	}
	total := len(refs)
	batches := refBatches(refs, maxRefBatchBytes)
	small := refBatches(refs, keyBodyBytes-256) // Room for the rest of the body.
	// Check everything first, so a bad entry late in the list or a list over
	// the plan's limit does not leave half of it saved.
	if dryRun || len(small) > 1 {
		usage, err := retrySafely(func() (*APIResponse, error) { return c.GetJSON(gameSettingsPath(game, "analytics/usage")) })
		if err != nil {
			return err
		}
		u, _ := usage.Data["usage"].(map[string]any)
		used, _ := u["bytes_used"].(float64)
		limit, _ := u["bytes_limit"].(float64)
		check := func(batches [][]json.RawMessage) (float64, error) {
			projected, start := used, 0
			for _, batch := range batches {
				d, err := send(batch, true)
				if err != nil {
					return 0, fmt.Errorf("checking entries %d to %d: %w\n  Nothing was saved", start, start+len(batch)-1, err)
				}
				p, _ := d["projected_bytes"].(float64)
				projected += p - used
				start += len(batch)
			}
			return projected, nil
		}
		projected, err := check(batches)
		// An API key gets a 400 for a large request that a login may send.
		var ae *apiError
		if errors.As(err, &ae) && ae.Status == http.StatusBadRequest && len(small) > len(batches) {
			batches = small
			projected, err = check(batches)
		}
		if err != nil {
			return err
		}
		if limit > 0 && projected > limit {
			return usageErrorf("these references need %.0f bytes of analytics data and the game's plan has %.0f. Nothing was saved", projected, limit)
		}
		if dryRun {
			if jsonOutput {
				return emit(map[string]any{"dry_run": true, "count": total, "requests": len(batches), "projected_bytes": projected, "bytes_limit": limit})
			}
			logf("Checked %d references in %d requests; nothing was saved. They would use %.0f of %.0f bytes\n", total, len(batches), projected, limit)
			return nil
		}
	}
	result := map[string]any{"ok": true, "count": total, "requests": len(batches)}
	saved := 0
	for _, batch := range batches {
		d, err := send(batch, false)
		if err != nil {
			return fmt.Errorf("%w\n  Saved %d of %d references. Run the command again; saved ones are updated, not repeated", err, saved, total)
		}
		saved += len(batch)
		result["usage"] = d["usage"]
		if len(batches) > 1 {
			logf("Saved %d of %d\n", saved, total)
		}
	}
	if jsonOutput {
		return emit(result)
	}
	logf("Synced %d references\n", total)
	return nil
}

// syncSchemas replaces the whole list, so it asks for the difference first and
// never removes a definition that the caller did not allow.
func syncSchemas(c *Client, path string, schemas any, dryRun, allowRemove bool) error {
	if list, ok := schemas.([]any); ok && len(list) == 0 {
		return usageErrorf("the list of schemas is empty. Nothing was saved")
	}
	plan, err := putSettings(c, path, map[string]any{"schemas": schemas, "dry_run": true})
	if err != nil {
		return err
	}
	removed, ok := plan.Data["removed"].([]any)
	if !ok {
		return fmt.Errorf("the server did not say what this would remove. Nothing was saved")
	}
	for _, key := range []string{"added", "changed", "removed"} {
		list, _ := plan.Data[key].([]any)
		names := make([]string, 0, len(list))
		for _, name := range list {
			names = append(names, fmt.Sprint(name))
		}
		if len(names) > 0 {
			logf("%s: %s\n", strings.ToUpper(key[:1])+key[1:], strings.Join(names, ", "))
		}
	}
	notes, _ := plan.Data["notes"].([]any)
	for _, note := range notes {
		logf("Note: %v\n", note)
	}
	if dryRun {
		if jsonOutput {
			return emit(plan.Data)
		}
		logf("Checked the schemas; nothing was saved\n")
		return nil
	}
	if len(removed) > 0 && !allowRemove {
		return usageErrorf("this would remove %d event definitions. Nothing was saved. Add them to the file, or run again with --allow-remove", len(removed))
	}
	// The service stops the save if anything else would go by now.
	resp, err := putSettings(c, path, map[string]any{"schemas": schemas, "dry_run": false, "expect_removed": removed})
	if err != nil {
		return err
	}
	if jsonOutput {
		return emit(resp.Data)
	}
	logf("Synced %s schemas\n", num(resp.Data["count"]))
	return nil
}

// refList checks the shape of a list. When an entity is listed twice the last
// one wins, as it does in the service.
func refList(list any) ([]json.RawMessage, error) {
	raw, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	var refs []json.RawMessage
	if json.Unmarshal(raw, &refs) != nil || len(refs) == 0 {
		return nil, usageErrorf("there are no references to sync")
	}
	at := map[string]int{}
	kept := refs[:0:0]
	for i, ref := range refs {
		var id struct {
			EntityType string `json:"entity_type"`
			EntityID   string `json:"entity_id"`
		}
		if json.Unmarshal(ref, &id) != nil {
			return nil, usageErrorf("reference %d is not an object with a text entity_type and entity_id", i)
		}
		key := strings.ToLower(strings.TrimSpace(id.EntityType)) + "\x00" + strings.TrimSpace(id.EntityID)
		if n, ok := at[key]; ok {
			kept[n] = ref
			continue
		}
		at[key] = len(kept)
		kept = append(kept, ref)
	}
	if n := len(refs) - len(kept); n > 0 {
		logf("%d entries repeat an entity_type and entity_id; the last one is used\n", n)
	}
	return kept, nil
}

// refBatches splits a list into requests of at most maxRefBatch entries and
// about maxBytes. An entry over maxBytes goes alone.
func refBatches(refs []json.RawMessage, maxBytes int) [][]json.RawMessage {
	var out [][]json.RawMessage
	start, size := 0, 0
	for i, ref := range refs {
		if i > start && (i-start == maxRefBatch || size+len(ref)+1 > maxBytes) {
			out = append(out, refs[start:i])
			start, size = i, 0
		}
		size += len(ref) + 1
	}
	return append(out, refs[start:])
}
