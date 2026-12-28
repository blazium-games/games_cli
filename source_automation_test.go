package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const tokenGame = "6ba7b810-9dad-11d1-80b4-00c04fd430c8"

func testAutomationToken() string { return "bgg_auto_" + tokenGame + "_" + strings.Repeat("a", 82) }

func TestGitTokenHelper(t *testing.T) {
	token := testAutomationToken()
	for _, other := range []string{"", token[:127], token + "0", token[:127] + "z", strings.Replace(token, tokenGame, "6ba7b810-9dad-11d1-80b4-00c04fd430c9", 1)} {
		if _, err := automationProfile(tokenGame, other); err == nil || strings.Contains(err.Error(), strings.Repeat("a", 40)) {
			t.Fatal("missing or mismatched token was accepted or disclosed")
		}
	}
	p, err := automationProfile(tokenGame, token)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.url(), token) || strings.Contains(strings.Join(gitAuthOptions(tokenGame, true), " "), token) {
		t.Fatal("unsafe remote or arguments")
	}
	path := "games/" + tokenGame + ".git"
	request := "protocol=https\nhost=" + gitHost + "\npath=" + path
	for _, c := range []struct {
		op, request string
		want        bool
	}{
		{"get", request, true}, {"get", request + "/info/lfs", true}, {"get", request + "/info/lfs/objects/batch", true},
		{"get", strings.Replace(request, "https", "http", 1), false}, {"get", strings.Replace(request, gitHost, "elsewhere.invalid", 1), false},
		{"get", strings.Replace(request, tokenGame, "another", 1), false}, {"get", request + ".other", false}, {"store", request, false}, {"erase", request, false},
	} {
		var b strings.Builder
		if err := gitHelper(context.Background(), p, c.op, strings.NewReader(c.request+"\n\n"), &b); err != nil {
			t.Fatal(err)
		}
		expected := ""
		if c.want {
			expected = "username=chauffeur\npassword=" + token + "\n\n"
		}
		if b.String() != expected {
			t.Fatal("unexpected Git helper response")
		}
	}
	for _, op := range []string{"request", "login", "logout", "watch", "upload"} {
		if gitAutomationCommand(&cobra.Command{Use: op}, nil, tokenGame, token) == nil {
			t.Fatal(op)
		}
	}
}

func TestGitTokenConnect(t *testing.T) {
	if err := exec.Command("git", "lfs", "version").Run(); err != nil {
		t.Skip("needs git-lfs")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "empty"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("BLAZIUM_GIT_TOKEN", testAutomationToken())
	if err := exec.Command("git", "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{Use: "connect"}
	cmd.SetContext(context.Background())
	for i := 0; i < 2; i++ {
		if err := gitAutomationCommand(cmd, nil, tokenGame, testAutomationToken()); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if strings.Contains(s, testAutomationToken()) || strings.Contains(s, "signingkey") || strings.Contains(s, "gpgsign") || strings.Count(s, gitHelperCommand(tokenGame, true)) != 1 || !strings.Contains(s, "git-lfs") {
		t.Fatal("unexpected automation configuration")
	}
}

func TestGitExactRemoteHead(t *testing.T) {
	ref := "refs/heads/topic/x"
	hash := strings.Repeat("e", 40)
	if got, err := parseRemoteHead(hash+"\t"+ref+"\r\n", ref); err != nil || got != hash {
		t.Fatal("missing commit")
	}
	if got, err := parseRemoteHead("", ref); err != nil || got != "" {
		t.Fatal("expected unborn branch")
	}
	alias := strings.Repeat("d", 40) + "\trefs/heads/archive/" + ref + "\n"
	target := hash + "\t" + ref + "\n"
	for _, lines := range []string{alias + target, target + alias} {
		if got, err := parseRemoteHead(lines, ref); err != nil || got != hash {
			t.Fatal("suffix match hid the exact branch")
		}
	}
	if got, err := parseRemoteHead(alias, ref); err != nil || got != "" {
		t.Fatal("selected a suffix instead of a missing branch")
	}
	for _, s := range []string{"bad", hash + "\t" + ref + "x", hash + "\t" + ref + "\n" + hash + "\t" + ref, "zz" + hash[2:] + "\t" + ref} {
		if _, err := parseRemoteHead(s, ref); err == nil {
			t.Fatal("accepted unrelated commit")
		}
	}
}
func TestGitAutomationDiagnostics(t *testing.T) {
	var diag gitDiagnostics
	_, _ = diag.Write([]byte("remote: Use chauffeur au"))
	_, _ = diag.Write([]byte("th login"))
	if !diag.denied || diag.retry != nil {
		t.Fatal("Git authentication error missed")
	}
}
