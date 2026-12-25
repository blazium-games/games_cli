package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

const maxRemoteConfigFileBytes = 2 << 20

var (
	rcFilePath     string
	rcOutPath      string
	rcPublish      bool
	rcDryRun       bool
	rcLiveOnly     bool
	rcNote         string
	rcTargetVer    int
	rcHistoryLimit int
)

var remoteConfigCmd = &cobra.Command{
	Use:   "config",
	Short: "Manage remote config settings, drafts, versions, and rollbacks",
	Long: `Read, push, publish, and roll back a game's remote configuration from CI or
the command line using a project deploy key.

Files passed to chauffeur config push may be JSON or YAML containing either a
top-level "settings" array or a bare array of setting objects.

` + authHelp,
}

var remoteConfigPushCmd = &cobra.Command{
	Use:   "push --file <path>",
	Short: "Push remote config settings from a JSON or YAML file",
	Example: `  chauffeur config push --file remote-config.json --dry-run
  chauffeur config push --file remote-config.json --publish --note "Winter event"`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		settings, err := readRemoteConfigSettingsFile(rcFilePath)
		if err != nil {
			return err
		}
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		body := map[string]any{
			"settings": settings,
			"dry_run":  rcDryRun,
			"publish":  rcPublish,
		}
		if note := strings.TrimSpace(rcNote); note != "" {
			body["note"] = note
		}
		resp, err := client.PutJSON("/tool/remote-config", body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(resp.Data)
		}
		printRemoteConfigMutation(resp.Data, rcDryRun, rcPublish)
		return nil
	},
}

var remoteConfigPullCmd = &cobra.Command{
	Use:   "pull",
	Short: "Pull current remote config settings (draft by default, or --live)",
	Example: `  chauffeur config pull
  chauffeur config pull --live --out remote-config.json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := client.GetJSON("/tool/remote-config")
		if err != nil {
			return err
		}
		if rcOutPath != "" {
			key := "draft"
			if rcLiveOnly {
				key = "live"
			}
			settings := resp.Data[key]
			if settings == nil {
				settings = []any{}
			}
			doc := map[string]any{
				"version":  resp.Data["live_version_tag"],
				"settings": settings,
			}
			encoded, err := encodeRemoteConfigDoc(rcOutPath, doc)
			if err != nil {
				return err
			}
			if err := writeFileNoFollow(rcOutPath, encoded, 0o644); err != nil {
				return err
			}
			if jsonOutput {
				return emit(map[string]any{"ok": true, "out": rcOutPath, "source": key, "live_version_tag": resp.Data["live_version_tag"]})
			}
			logf("Wrote %s remote config to %s\n", key, rcOutPath)
			return nil
		}
		if jsonOutput {
			return emit(resp.Data)
		}
		printRemoteConfigState(resp.Data)
		return nil
	},
}

var remoteConfigPublishCmd = &cobra.Command{
	Use:   "publish",
	Short: "Publish the saved remote config draft to players",
	Example: `  chauffeur config publish --dry-run
  chauffeur config publish --note "Release 1.2 tuning"`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		body := map[string]any{"dry_run": rcDryRun}
		if note := strings.TrimSpace(rcNote); note != "" {
			body["note"] = note
		}
		resp, err := client.PostJSON("/tool/remote-config/publish", body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(resp.Data)
		}
		printRemoteConfigMutation(resp.Data, rcDryRun, true)
		return nil
	},
}

var remoteConfigRollbackCmd = &cobra.Command{
	Use:   "rollback",
	Short: "Roll back live remote config to the previous version in one step",
	Example: `  chauffeur config rollback
  chauffeur config rollback --version 2 --note "Revert holiday promo"`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if rcTargetVer < 0 {
			return usageErrorf("--version must be a positive version number")
		}
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		body := map[string]any{"dry_run": rcDryRun}
		if rcTargetVer > 0 {
			body["target_version"] = rcTargetVer
		}
		if note := strings.TrimSpace(rcNote); note != "" {
			body["note"] = note
		}
		resp, err := client.PostJSON("/tool/remote-config/rollback", body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(resp.Data)
		}
		if rcDryRun {
			logf("Dry run: would roll back to version %v\n", resp.Data["target_version"])
		} else {
			logf("Rolled back remote config to version %v (now live as %v)\n", resp.Data["rolled_back_to"], resp.Data["version_tag"])
		}
		printRemoteConfigDiff(resp.Data["diff"])
		return nil
	},
}

var remoteConfigHistoryCmd = &cobra.Command{
	Use:   "history",
	Short: "List published remote config versions",
	Example: `  chauffeur config history
  chauffeur config history --limit 10 --json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if rcHistoryLimit < 0 || rcHistoryLimit > 50 {
			return usageErrorf("--limit must be between 1 and 50")
		}
		path := "/tool/remote-config/history"
		if rcHistoryLimit > 0 {
			q := url.Values{"limit": {strconv.Itoa(rcHistoryLimit)}}
			path += "?" + q.Encode()
		}
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := client.GetJSON(path)
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(resp.Data)
		}
		printRemoteConfigHistory(resp.Data)
		return nil
	},
}

func init() {
	remoteConfigPushCmd.Flags().StringVarP(&rcFilePath, "file", "f", "", "Path to a JSON or YAML remote config file (required)")
	_ = remoteConfigPushCmd.MarkFlagRequired("file")
	remoteConfigPushCmd.Flags().BoolVar(&rcPublish, "publish", false, "Publish the pushed settings immediately instead of saving only a draft")
	remoteConfigPushCmd.Flags().BoolVar(&rcDryRun, "dry-run", false, "Validate and preview changes without saving or publishing")
	remoteConfigPushCmd.Flags().StringVar(&rcNote, "note", "", "Optional note recorded in version history when publishing")

	remoteConfigPullCmd.Flags().StringVarP(&rcOutPath, "out", "o", "", "Write pulled settings to a JSON or YAML file instead of stdout")
	remoteConfigPullCmd.Flags().BoolVar(&rcLiveOnly, "live", false, "Pull the published live snapshot instead of the current draft")

	remoteConfigPublishCmd.Flags().BoolVar(&rcDryRun, "dry-run", false, "Preview what publishing the current draft would change")
	remoteConfigPublishCmd.Flags().StringVar(&rcNote, "note", "", "Optional note recorded in version history")

	remoteConfigRollbackCmd.Flags().IntVar(&rcTargetVer, "version", 0, "Specific historical version number to restore (defaults to the previous version)")
	remoteConfigRollbackCmd.Flags().BoolVar(&rcDryRun, "dry-run", false, "Preview what rolling back would change without publishing")
	remoteConfigRollbackCmd.Flags().StringVar(&rcNote, "note", "", "Optional note recorded in version history")

	remoteConfigHistoryCmd.Flags().IntVar(&rcHistoryLimit, "limit", 0, "Maximum versions to return, 1 to 50 (default 20)")

	remoteConfigCmd.AddCommand(
		remoteConfigPushCmd,
		remoteConfigPullCmd,
		remoteConfigPublishCmd,
		remoteConfigRollbackCmd,
		remoteConfigHistoryCmd,
	)
	rootCmd.AddCommand(remoteConfigCmd)
}

func readRemoteConfigSettingsFile(path string) ([]any, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, usageErrorf("--file is required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, usageErrorf("could not read %s: %v", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, usageErrorf("refusing to read remote config through symlink %s", path)
	}
	if info.Size() > maxRemoteConfigFileBytes {
		return nil, usageErrorf("%s is larger than 2 MiB", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseRemoteConfigSettingsBytes(raw)
}

func parseRemoteConfigSettingsBytes(raw []byte) ([]any, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, usageErrorf("remote config file is empty")
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		if yerr := yaml.Unmarshal(raw, &decoded); yerr != nil {
			return nil, usageErrorf("remote config file must be valid JSON or YAML: %v", err)
		}
		decoded = normalizeYAMLValue(decoded)
	}
	switch v := decoded.(type) {
	case []any:
		return v, nil
	case map[string]any:
		if s, ok := v["settings"]; ok {
			if list, ok := s.([]any); ok {
				return list, nil
			}
			return nil, usageErrorf("settings field must be a JSON or YAML array")
		}
		return nil, usageErrorf("remote config object must contain a settings array")
	default:
		return nil, usageErrorf("remote config file must contain a settings array or object with a settings field")
	}
}

func normalizeYAMLValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeYAMLValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[fmt.Sprint(k)] = normalizeYAMLValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeYAMLValue(item)
		}
		return out
	default:
		return v
	}
}

func encodeRemoteConfigDoc(path string, doc map[string]any) ([]byte, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".yml" || ext == ".yaml" {
		return yaml.Marshal(doc)
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func printRemoteConfigState(d map[string]any) {
	liveTag := fmt.Sprint(d["live_version_tag"])
	if liveTag == "" || liveTag == "<nil>" {
		liveTag = "unpublished"
	}
	logf("live %s  draft revision %v  unpublished changes %v\n", liveTag, d["draft_revision"], d["has_unpublished_changes"])
	draft, _ := d["draft"].([]any)
	if len(draft) == 0 {
		logf("no settings configured\n")
		return
	}
	for _, item := range draft {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		rules, _ := m["rules"].([]any)
		logf("  %-24v %-8v default=%v (%d rules)\n", m["key"], m["type"], m["default_value"], len(rules))
	}
}

func printRemoteConfigMutation(d map[string]any, dryRun, published bool) {
	if dryRun {
		logf("Dry run valid (%v settings)\n", d["setting_count"])
	} else if published {
		logf("Published remote config %v\n", d["live_version_tag"])
	} else {
		logf("Saved remote config draft (revision %v)\n", d["draft_revision"])
	}
	printRemoteConfigDiff(d["diff"])
}

func printRemoteConfigDiff(raw any) {
	diff, _ := raw.(map[string]any)
	if diff == nil {
		return
	}
	for _, label := range []string{"added", "changed", "removed"} {
		list, _ := diff[label].([]any)
		if len(list) == 0 {
			continue
		}
		names := make([]string, 0, len(list))
		for _, item := range list {
			names = append(names, fmt.Sprint(item))
		}
		logf("  %s: %s\n", label, strings.Join(names, ", "))
	}
}

func printRemoteConfigHistory(d map[string]any) {
	versions, _ := d["versions"].([]any)
	if len(versions) == 0 {
		logf("no published versions\n")
		return
	}
	for _, item := range versions {
		v, _ := item.(map[string]any)
		if v == nil {
			continue
		}
		mark := " "
		if live, _ := v["is_live"].(bool); live {
			mark = "*"
		}
		logf("%s %-6v  %v settings  %v  %v  %v\n", mark, v["version_tag"], v["setting_count"], v["source"], v["published_at"], v["note"])
	}
}
