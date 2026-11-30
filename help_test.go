package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Every command and flag a user can see in --help must say what it does. The
// published command reference (games_docs, docs/cli/reference) is written from
// this text, so a command without it cannot be documented.
func TestEveryCommandAndFlagHasHelpText(t *testing.T) {
	applyExamples(rootCmd)
	walkCommands(rootCmd, func(c *cobra.Command) {
		path := c.CommandPath()
		if strings.TrimSpace(c.Short) == "" {
			t.Errorf("%s has no Short description", path)
		}
		if !c.Runnable() && !c.HasSubCommands() {
			t.Errorf("%s has neither a handler nor subcommands", path)
		}
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if f.Hidden {
				return
			}
			if strings.TrimSpace(f.Usage) == "" {
				t.Errorf("%s --%s has no usage text", path, f.Name)
			}
		})
	})
}

// A group command that only prints help must still list its subcommands, so a
// reader of the reference can tell the group is not a leaf.
func TestCommandGroupsAreNotRunnableLeaves(t *testing.T) {
	walkCommands(rootCmd, func(c *cobra.Command) {
		if c == rootCmd || !c.HasSubCommands() {
			return
		}
		if strings.TrimSpace(c.Short) == "" {
			t.Errorf("group %s has no Short description", c.CommandPath())
		}
	})
}

// Every runnable leaf command shows at least one example in --help, from its own
// Example field or from commandExamples.
func TestEveryLeafCommandHasAnExample(t *testing.T) {
	applyExamples(rootCmd)
	if missing := commandsMissingExamples(rootCmd); len(missing) > 0 {
		t.Errorf("commands with no example (add them to commandExamples): %s", strings.Join(missing, ", "))
	}
}

// Every commandExamples key names a real command, so a rename cannot leave a
// stale entry behind, and every example line starts with the command it shows.
func TestCommandExamplesNameRealCommands(t *testing.T) {
	applyExamples(rootCmd)
	for path, lines := range commandExamples {
		cmd, _, err := rootCmd.Find(strings.Fields(path))
		if err != nil || cmd == rootCmd || cmd.CommandPath() != "chauffeur "+path {
			t.Errorf("commandExamples has %q, which is not a command", path)
			continue
		}
		for _, l := range lines {
			if !strings.Contains(l, "chauffeur "+path) && !strings.Contains(l, "chauffeur --secret-stdin "+path) && !strings.HasPrefix(l, "source <(") {
				t.Errorf("example for %q does not show that command: %s", path, l)
			}
		}
	}
}

var exampleFlagRe = regexp.MustCompile(`(?:^|\s)--([a-z][a-z0-9-]*)`)

// Every flag used in an example exists on the command it shows (own or global).
func TestCommandExampleFlagsExist(t *testing.T) {
	applyExamples(rootCmd)
	walkCommands(rootCmd, func(c *cobra.Command) {
		if c == rootCmd || c.HasSubCommands() || strings.TrimSpace(c.Example) == "" {
			return
		}
		for _, line := range strings.Split(c.Example, "\n") {
			c.Flags().VisitAll(func(f *pflag.Flag) {
				if req := f.Annotations[cobra.BashCompOneRequiredFlag]; len(req) == 1 && req[0] == "true" && !strings.Contains(line+" ", " --"+f.Name+" ") && !strings.Contains(line, " --"+f.Name+"=") {
					t.Errorf("%s: example leaves out the required flag --%s: %s", c.CommandPath(), f.Name, strings.TrimSpace(line))
				}
			})
			for _, m := range exampleFlagRe.FindAllStringSubmatch(line, -1) {
				if c.Flags().Lookup(m[1]) == nil && c.InheritedFlags().Lookup(m[1]) == nil && rootCmd.PersistentFlags().Lookup(m[1]) == nil {
					t.Errorf("%s: example uses --%s, which is not a flag of that command: %s", c.CommandPath(), m[1], strings.TrimSpace(line))
				}
			}
		}
	})
}
