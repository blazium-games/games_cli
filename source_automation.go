package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// The public game UID in the prefix lets a credential helper reject the
// wrong remote before handing anything to Git. The server verifies scope.
func automationProfile(game, token string) (gitProfile, error) {
	prefix := "bgg_auto_" + game + "_"
	if !loginUUIDRe.MatchString(game) || !strings.HasPrefix(token, prefix) || len(token) != 128 {
		return gitProfile{}, usageErrorf("set BLAZIUM_GIT_TOKEN to the automation token for the exact game UID passed to --game")
	}
	raw, err := hex.DecodeString(token[len(prefix):])
	if err != nil || len(raw) != 41 {
		return gitProfile{}, usageErrorf("check BLAZIUM_GIT_TOKEN in the job's secret settings")
	}
	return gitProfile{GameID: game, Token: token, automation: true}, nil
}

func gitHelperCommand(game string, automation bool) string {
	helper := "!chauffeur git-credential --game " + game
	if automation {
		helper += " --automation"
	}
	return helper
}

func gitAuthOptions(game string, automation bool) []string {
	prefix := "credential.https://" + gitHost + "."
	return []string{"-c", prefix + "useHttpPath=true", "-c", prefix + "helper=", "-c", prefix + "helper=" + gitHelperCommand(game, automation), "-c", "http.followRedirects=false"}
}

func gitJobEnv() []string {
	return append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=Never", "GIT_ASKPASS=", "SSH_ASKPASS=")
}

func gitAutomationCommand(cmd *cobra.Command, args []string, game, token string) error {
	p, err := automationProfile(game, token)
	if err != nil {
		return err
	}
	switch cmd.Name() {
	case "git-credential":
		return gitHelper(cmd.Context(), p, args[0], cmd.InOrStdin(), cmd.OutOrStdout())
	case "head", "status":
		return gitRemoteHead(cmd, p, game)
	case "clone", "fetch", "pull", "push", "connect":
		return manageGit(cmd, args, game, "", p.url())
	default:
		return usageErrorf("automation tokens are for Git and LFS only. Manage tokens on the game's Source page")
	}
}

func parseRemoteHead(out string, ref string) (string, error) {
	// Git also matches patterns after a slash, so a branch named
	// archive/refs/heads/main can appear beside refs/heads/main.
	var commit string
	for line := range strings.Lines(out) {
		hash, name, ok := strings.Cut(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), "\t")
		if ok && strings.HasSuffix(name, "/"+ref) {
			continue
		}
		if _, err := hex.DecodeString(hash); !ok || name != ref || commit != "" || len(hash) != 40 || err != nil {
			return "", errors.New("unexpected Git reference response")
		}
		commit = hash
	}
	return commit, nil
}

// Query an exact branch without a clone, an LFS download or a local polling service.
func gitRemoteHead(cmd *cobra.Command, p gitProfile, game string) error {
	branch := "main"
	if cmd.Name() == "head" {
		branch, _ = cmd.Flags().GetString("branch")
	}
	ref := "refs/heads/" + branch
	if branch == "" || exec.CommandContext(cmd.Context(), "git", "check-ref-format", ref).Run() != nil {
		return usageErrorf("check the branch name and that Git is installed")
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "chauffeur-ref-*")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	c := exec.CommandContext(ctx, "git", append(gitAuthOptions(game, p.automation), "ls-remote", "--refs", "--", p.url(), ref)...)
	c.Dir = dir
	c.Env = gitJobEnv()
	var data bytes.Buffer
	var diag gitDiagnostics
	c.Stdout, c.Stderr = &data, &diag
	if err := c.Run(); err != nil {
		if diag.retry != nil {
			return diag.retry
		}
		if p.automation {
			return fmt.Errorf("cannot read the repository. Check BLAZIUM_GIT_TOKEN, its expiry and the game UID, and make sure chauffeur is on PATH: %w", err)
		}
		return fmt.Errorf("cannot read the repository. Check Git access and that chauffeur is on PATH: %w", err)
	}
	hash, err := parseRemoteHead(data.String(), ref)
	if err != nil {
		return err
	}
	if jsonOutput {
		return emit(map[string]any{"game_id": p.GameID, "ready": true, "url": p.url(), "ref": ref, "commit": hash})
	}
	if cmd.Name() == "status" {
		logf("Private repository reachable. %s\n", p.url())
	} else if hash != "" {
		fmt.Fprintln(cmd.OutOrStdout(), hash)
	}
	return nil
}
