package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

var progressFile string

var progressCmd = &cobra.Command{
	Use:   "progress",
	Short: "Show or replace achievements, stats, funnels, and presence writers",
}

var progressShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Print the current progress definitions",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := client.GetJSON("/tool/progress")
		if err != nil {
			return err
		}
		return emitOrPrint(resp.Data)
	},
}

var progressApplyCmd = &cobra.Command{
	Use:   "apply --file progress.yml",
	Short: "Replace each section that the file includes (needs a developer login, not a deploy key)",
	Long: `Replace the achievements, stats, funnels, and presence writers in progress.yml.
A section the file leaves out stays as it is.

A deploy key cannot do this. Set BLAZIUM_BEARER_TOKEN to a developer login token
or to an API key with the mcp:catalog.write scope, and name the game with --game
or BLAZIUM_GAME_UID.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		sections, err := readProgressFile(progressFile)
		if err != nil {
			return err
		}
		client, game, err := accountClient(cmd, "progress apply", progressScope)
		if err != nil {
			return err
		}
		return runProgressApply(client, game, sections)
	},
}

type progressFileDoc struct {
	Spec            string         `yaml:"spec"`
	Achievements    *[]progressDef `yaml:"achievements"`
	Stats           *[]progressDef `yaml:"stats"`
	Funnels         *[]progressDef `yaml:"funnels"`
	PresenceWriters *[]string      `yaml:"presence_writers"`
}

type progressDef struct {
	Slug    string   `yaml:"slug" json:"slug,omitempty"`
	Name    string   `yaml:"name" json:"name,omitempty"`
	Op      string   `yaml:"op" json:"op,omitempty"`
	Writers []string `yaml:"writers" json:"writers"`
}

const progressScope = "mcp:catalog.write"

// progressSection is one list, saved by its own route.
type progressSection struct {
	name, path, field string
	value             any
}

func readProgressFile(path string) ([]progressSection, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, usageErrorf("read %s: %v", path, err)
	}
	var doc progressFileDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, usageErrorf("progress file: %v", err)
	}
	if doc.Spec != "progress" {
		return nil, usageErrorf("spec must be progress")
	}
	var out []progressSection
	if doc.Achievements != nil {
		out = append(out, progressSection{"achievements", "achievements", "achievements", *doc.Achievements})
	}
	if doc.Stats != nil {
		out = append(out, progressSection{"stats", "stats", "stats", *doc.Stats})
	}
	if doc.Funnels != nil {
		out = append(out, progressSection{"funnels", "funnels", "funnels", *doc.Funnels})
	}
	// Presence writers need no paid plan, so they go last: a plan refusal then
	// leaves the game as it was.
	if doc.PresenceWriters != nil {
		out = append(out, progressSection{"presence_writers", "presence-writers", "writers", *doc.PresenceWriters})
	}
	if len(out) == 0 {
		return nil, usageErrorf("the file has no achievements, stats, funnels, or presence_writers section")
	}
	return out, nil
}

func runProgressApply(client *Client, game string, sections []progressSection) error {
	saved := map[string]any{}
	var names []string
	for _, s := range sections {
		resp, err := putSettings(client, gameSettingsPath(game, s.path), map[string]any{s.field: s.value})
		if err != nil {
			done := "Nothing was saved"
			if len(names) > 0 {
				done = "Already saved: " + strings.Join(names, ", ")
			}
			// Without an answer, or after a server error, the change may be in.
			if transient(err) {
				done += ". " + s.name + " may have been saved too"
				if len(names) == 0 {
					done = s.name + " may have been saved"
				}
			}
			return signInHint(fmt.Errorf("%s: %w\n  %s. Fix this and run the command again", s.name, err, done), "progress apply", progressScope)
		}
		saved[s.name] = resp.Data[s.field]
		names = append(names, s.name)
	}
	if jsonOutput {
		return emit(saved)
	}
	logf("Saved %s\n", strings.Join(names, ", "))
	return nil
}

func init() {
	progressApplyCmd.Flags().StringVar(&progressFile, "file", "", "Path to progress.yml")
	_ = progressApplyCmd.MarkFlagRequired("file")
	progressCmd.AddCommand(progressShowCmd, progressApplyCmd)
}
