package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const gitHost = "git.blazium.games"

const gitRepositoryBusy = 4295

// Never show a proxy response or device grant as part of a retry message.
func gitRetryError(code int, retryAfter string) *apiError {
	message, seconds := "Too many Git requests.", 60
	if code == gitRepositoryBusy {
		message, seconds = "The repository is busy.", 3
	}
	if n, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && n > 0 && n <= 86400 {
		seconds = n
	}
	return &apiError{Status: http.StatusTooManyRequests, Code: code, Message: message, RetryAfterSeconds: seconds}
}

type gitProfile struct {
	automation bool
	GameID     string    `json:"game_id"`
	Token      string    `json:"access_token"`
	Expires    time.Time `json:"expires_at"`
}
type gitResult struct {
	gitProfile
	Code     string `json:"user_code"`
	Device   string `json:"device_code"`
	State    string `json:"state"`
	Ready    bool   `json:"ready"`
	URL      string `json:"url"`
	Password string `json:"password"`
	Expiry   int64  `json:"expiry"`
}

func gitName(game string) string {
	return strings.Replace(loginFileName(game), "upload-login-", "git-login-", 1)
}
func gitKey(dir, game string) string { return filepath.Join(dir, gitName(game)+".ed25519") }
func gitEntropy(game string) []byte  { return []byte("blazium-git-v1:" + game) }
func gitAPI(ctx context.Context, path string, data map[string]string, secret string) (result gitResult, err error) {
	_, b, err := loginPost(ctx, loginHTTPClient(), "/public/source/"+path, data, secret)
	if err != nil {
		return result, err
	}
	err = json.Unmarshal(b, &result)
	return result, err
}
func (p gitProfile) call(ctx context.Context, action string) (gitResult, error) {
	return gitAPI(ctx, "client", map[string]string{"game": p.GameID, "action": action, "access_token": p.Token}, p.Token)
}
func (p gitProfile) url() string { return "https://" + gitHost + "/games/" + p.GameID + ".git" }
func readGitProfile(dir, game string) (p gitProfile, err error) {
	b, err := loginReadPrivateFile(filepath.Join(dir, gitName(game)))
	if err != nil {
		return p, err
	}
	raw, err := loginSecrets.unprotect(b, gitEntropy(game))
	if err != nil {
		return p, err
	}
	defer clear(raw)
	if json.Unmarshal(raw, &p) != nil || !loginUUIDRe.MatchString(p.GameID) || !loginOpaqueRe.MatchString(p.Token) {
		return p, fmt.Errorf("invalid Git login")
	}
	return p, nil
}
func sourceLogin(cmd *cobra.Command, dir, game string) error {
	key := gitKey(dir, game)
	if _, err := os.Lstat(key); os.IsNotExist(err) {
		if err := exec.CommandContext(cmd.Context(), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key, "-C", "chauffeur").Run(); err != nil {
			return fmt.Errorf("install OpenSSH to create a private signing key: %w", err)
		}
	}
	pub, err := os.ReadFile(key + ".pub")
	parts := strings.Fields(string(pub))
	if err != nil || len(parts) < 2 || parts[0] != "ssh-ed25519" {
		return fmt.Errorf("cannot read your Chauffeur signing key")
	}
	decoded, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return err
	}
	fp := sha256.Sum256(decoded)
	name, _ := cmd.Flags().GetString("name")
	start, err := gitAPI(cmd.Context(), "device", map[string]string{"name": name, "game": game, "signer": parts[1]}, "")
	if err != nil {
		return err
	}
	if !loginUserCodeRe.MatchString(start.Code) || !loginOpaqueRe.MatchString(start.Device) {
		return fmt.Errorf("unexpected approval response")
	}
	page := "https://blazium.games/edit/" + game + "/source"
	fmt.Fprintf(cmd.ErrOrStderr(), "Open %s and enter %s. Confirm this key only on your own device.\nSHA256:%s\n", page, start.Code, base64.RawStdEncoding.EncodeToString(fp[:]))
	noBrowser, _ := cmd.Flags().GetBool("device")
	if !noBrowser {
		if err := loginOpenBrowser(page); err != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), "Open the link above in your browser to continue.")
		}
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
	defer cancel()
	for {
		if err := sleepContext(ctx, 5*time.Second); err != nil {
			return fmt.Errorf("approval ended: %w", err)
		}
		result, err := gitAPI(ctx, "token", map[string]string{"device_code": start.Device, "grant_type": "urn:ietf:params:oauth:grant-type:device_code"}, start.Device)
		if err != nil {
			return err
		}
		if result.State == "authorization_pending" {
			continue
		}
		if result.State != "active" || !loginUUIDRe.MatchString(result.GameID) || !loginOpaqueRe.MatchString(result.Token) || !result.Expires.After(time.Now()) {
			return fmt.Errorf("invalid approval response")
		}
		data, _ := json.Marshal(result.gitProfile)
		defer clear(data)
		blob, err := loginSecrets.protect(data, gitEntropy(game))
		if err != nil {
			return err
		}
		if err := loginWriteAtomic(dir, gitName(game), blob); err != nil {
			return err
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "game_id": result.GameID, "expires_at": result.Expires})
		}
		logf("Git login saved. Run chauffeur repo request --game %s or connect an existing repository.\n", game)
		return nil
	}
}
func gitHelper(ctx context.Context, p gitProfile, operation string, in io.Reader, out io.Writer) error {
	if operation != "get" {
		return nil
	}
	scanner := bufio.NewScanner(io.LimitReader(in, 16384))
	fields := map[string]string{}
	for scanner.Scan() {
		if scanner.Text() == "" {
			break
		}
		k, v, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			return nil
		}
		fields[k] = v
	}
	path := "games/" + p.GameID + ".git"
	if scanner.Err() != nil || fields["protocol"] != "https" || fields["host"] != gitHost || !(fields["path"] == path || fields["path"] == path+"/info/lfs" || strings.HasPrefix(fields["path"], path+"/info/lfs/objects/")) {
		return nil
	}
	if p.automation {
		_, err := fmt.Fprintf(out, "username=chauffeur\npassword=%s\n\n", p.Token)
		return err
	}
	if !p.Expires.After(time.Now()) {
		return fmt.Errorf("your Git login expired")
	}
	res, err := p.call(ctx, "credential")
	if err != nil {
		return err
	}
	if !loginOpaqueRe.MatchString(res.Password) || !strings.HasPrefix(res.Password, "bgg_") || res.Expiry <= time.Now().Unix() {
		return fmt.Errorf("invalid Git credential")
	}
	_, err = fmt.Fprintf(out, "username=chauffeur\npassword=%s\npassword_expiry_utc=%d\n\n", res.Password, res.Expiry)
	return err
}

// Git may fail after the API preflight, during the transfer or a credential
// exchange. Match only the host and helper diagnostics, including split writes.
// The output stays on stderr and is never copied to the JSON error.
type gitDiagnostics struct {
	tail   string
	retry  *apiError
	denied bool
}

func (d *gitDiagnostics) Write(p []byte) (int, error) {
	text := d.tail + string(p)
	if strings.Contains(text, "Use chauffeur auth login") || strings.Contains(text, "Authentication failed") || strings.Contains(text, "The requested URL returned error: 403") {
		d.denied = true
	}
	switch {
	case strings.Contains(text, "A transfer is in progress. Retry shortly."),
		strings.Contains(text, "API error [4295]: The repository is busy."):
		d.retry = gitRetryError(gitRepositoryBusy, "")
	case strings.Contains(text, "Too many authentication attempts. Retry in a minute."),
		strings.Contains(text, "API error [4290]: Too many Git requests."):
		d.retry = gitRetryError(4290, "")
	case d.retry == nil && (strings.Contains(text, "The requested URL returned error: 429") ||
		strings.Contains(text, "RPC failed; HTTP 429")):
		// Some versions of Git report the status without the server's reason.
		d.retry = gitRetryError(0, "")
		d.retry.Message = "Git returned HTTP 429. The repository may be busy or a request limit was reached."
	}
	d.tail = strings.Clone(text[max(0, len(text)-80):])
	return len(p), nil
}

func runGit(cmd *cobra.Command, dir string, args ...string) error {
	c := exec.CommandContext(cmd.Context(), "git", args...)
	c.Dir = dir
	if _, ok := os.LookupEnv("BLAZIUM_GIT_TOKEN"); ok {
		c.Env = gitJobEnv()
	}
	c.Stdin = cmd.InOrStdin()
	var diagnostics gitDiagnostics
	stream := io.MultiWriter(cmd.ErrOrStderr(), &diagnostics)
	c.Stdout, c.Stderr = stream, stream
	err := c.Run()
	if err != nil && cmd.Context().Err() == nil && diagnostics.retry != nil {
		return diagnostics.retry
	}
	if err != nil && diagnostics.denied && c.Env != nil {
		return fmt.Errorf("access to Git was denied. Check BLAZIUM_GIT_TOKEN, its expiry and the required read or push permission: %w", err)
	}
	return err
}
func sourceCommand(cmd *cobra.Command, args []string) error {
	game, err := loginGameFlag(cmd)
	if err != nil {
		return err
	}
	if loginCustomServices(cmd) {
		return usageErrorf("Git login only uses the default Blazium endpoints")
	}
	op := cmd.Name()
	requireAutomation, _ := cmd.Flags().GetBool("automation")
	if token, set := os.LookupEnv("BLAZIUM_GIT_TOKEN"); set || requireAutomation {
		return gitAutomationCommand(cmd, args, game, token)
	}
	dir, err := loginStoreDir(op == "login")
	if err != nil {
		return fmt.Errorf("run chauffeur auth login --game %s", game)
	}
	if op == "login" {
		return sourceLogin(cmd, dir, game)
	}
	p, err := readGitProfile(dir, game)
	if err != nil {
		return fmt.Errorf("run chauffeur auth login --game %s", game)
	}
	if op == "git-credential" {
		return gitHelper(cmd.Context(), p, args[0], cmd.InOrStdin(), cmd.OutOrStdout())
	}
	if op == "head" {
		return gitRemoteHead(cmd, p, game)
	}
	if op == "logout" {
		_, remoteErr := p.call(cmd.Context(), "logout")
		if err := os.Remove(filepath.Join(dir, gitName(game))); err != nil {
			return err
		}
		if remoteErr != nil {
			var ae *apiError
			if errors.As(remoteErr, &ae) && ae.Status == http.StatusTooManyRequests {
				return fmt.Errorf("local login erased. Revoke the device on the Source page. %w", ae)
			}
			return fmt.Errorf("local login erased. Revoke the device on the Source page")
		}
		if jsonOutput {
			return emit(map[string]bool{"removed": true})
		}
		logln("Git login revoked. Your signing key is preserved.")
		return nil
	}
	action := "status"
	if op == "request" {
		action = "create"
	}
	r, err := p.call(cmd.Context(), action)
	if err != nil {
		return err
	}
	if r.GameID != p.GameID || r.Ready && r.URL != p.url() {
		return fmt.Errorf("repository identity mismatch")
	}
	if op == "request" || op == "status" {
		if jsonOutput {
			return emit(map[string]any{"game_id": p.GameID, "ready": r.Ready, "url": r.URL, "expires_at": p.Expires})
		}
		if r.Ready {
			logf("Private repository ready with Git LFS. %s\n", r.URL)
		} else {
			logf("No repository yet. Run chauffeur repo request --game %s\n", game)
		}
		return nil
	}
	if !r.Ready {
		return fmt.Errorf("run chauffeur repo request --game %s", game)
	}
	return manageGit(cmd, args, game, gitKey(dir, game), p.url())
}
func manageGit(cmd *cobra.Command, args []string, game, key, url string) error {
	op := cmd.Name()
	if err := runGit(cmd, "", "lfs", "version"); err != nil {
		return fmt.Errorf("install Git LFS before connecting a game")
	}
	dir := ""
	prefix := "credential.https://" + gitHost + "."
	automation := key == ""
	helper := gitHelperCommand(game, automation)
	transfer := func(args ...string) error {
		if automation {
			args = append(gitAuthOptions(game, true), args...)
		}
		return runGit(cmd, "", args...)
	}
	if op == "clone" {
		dir = game
		if len(args) > 0 {
			dir = args[0]
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			return fmt.Errorf("choose a new directory for your clone")
		}
		clone := append(gitAuthOptions(game, automation), "-c", "filter.lfs.process=git-lfs filter-process", "-c", "filter.lfs.required=true", "clone", "--origin", "blazium", "--", url, dir)
		if err := runGit(cmd, "", clone...); err != nil {
			return err
		}
	}
	rem := exec.CommandContext(cmd.Context(), "git", "remote", "get-url", "--all", "blazium")
	rem.Dir = dir
	b, err := rem.Output()
	exists := err == nil
	if exists && strings.TrimSpace(string(b)) != url {
		return fmt.Errorf("the blazium remote already points elsewhere. Existing remotes were left alone")
	}
	if op == "connect" || op == "clone" {
		if err := runGit(cmd, dir, "rev-parse", "--show-toplevel"); err != nil {
			return fmt.Errorf("run git init or open your existing project first")
		}
		if err := runGit(cmd, dir, "lfs", "install", "--local"); err != nil {
			return fmt.Errorf("check your existing pre-push hook before enabling Git LFS")
		}
		settings := [][2]string{{prefix + "useHttpPath", "true"}, {prefix + "helper", ""}, {"http.https://" + gitHost + ".followRedirects", "false"}}
		if !automation {
			settings = append(settings, [2]string{"gpg.format", "ssh"}, [2]string{"user.signingkey", filepath.ToSlash(key)}, [2]string{"commit.gpgsign", "true"})
		}
		for _, pair := range settings {
			if err := runGit(cmd, dir, "config", "--local", "--replace-all", pair[0], pair[1]); err != nil {
				return err
			}
		}
		if err := runGit(cmd, dir, "config", "--local", "--add", prefix+"helper", helper); err != nil {
			return err
		}
		if !exists {
			if err := runGit(cmd, dir, "remote", "add", "blazium", url); err != nil {
				return err
			}
		}
		if jsonOutput {
			return emit(map[string]any{"remote": "blazium", "url": url, "lfs": true})
		}
		if automation {
			logln("Connected blazium with Git LFS. Supply BLAZIUM_GIT_TOKEN for each job. Existing commit signing settings are unchanged.")
			return nil
		}
		logln("Connected blazium. Git LFS and SSH commit signing are enabled in this project. Push your first signed commit with git push blazium HEAD:main.")
		return nil
	}
	if !exists {
		return fmt.Errorf("run chauffeur repo connect --game %s", game)
	}
	push := exec.CommandContext(cmd.Context(), "git", "remote", "get-url", "--push", "--all", "blazium")
	to, err := push.Output()
	if err != nil || strings.TrimSpace(string(to)) != url {
		return fmt.Errorf("unexpected push URL for blazium")
	}
	switch op {
	case "fetch":
		return transfer("fetch", "blazium")
	case "pull":
		branch, _ := cmd.Flags().GetString("branch")
		if branch == "" || exec.CommandContext(cmd.Context(), "git", "check-ref-format", "refs/heads/"+branch).Run() != nil {
			return usageErrorf("invalid branch")
		}
		return transfer("pull", "--ff-only", "blazium", "refs/heads/"+branch)
	case "push":
		branch, _ := cmd.Flags().GetString("branch")
		if err := exec.CommandContext(cmd.Context(), "git", "check-ref-format", "refs/heads/"+branch).Run(); err != nil {
			return fmt.Errorf("invalid branch")
		}
		return transfer("push", "blazium", "HEAD:refs/heads/"+branch)
	}
	return nil
}
func init() {
	ac := &cobra.Command{Use: "auth", Short: "Approve a device for private game source"}
	rc := &cobra.Command{Use: "repo", Short: "Manage a private game repository with Git LFS"}
	for _, spec := range []struct {
		parent    *cobra.Command
		use, help string
	}{
		{ac, "login", "Approve Git access in the browser and prepare a local SSH signing key"},
		{ac, "status", "Check Git login and repository availability"},
		{ac, "logout", "Revoke this Git device and erase its local login"},
		{rc, "request", "Create an empty private Git repository for a game you own"},
		{rc, "status", "Show the repository address and availability"},
		{rc, "connect", "Connect blazium and enable Git LFS"},
		{rc, "clone [directory]", "Clone the repository with Git LFS"},
		{rc, "fetch", "Fetch changes from blazium"},
		{rc, "pull", "Fast-forward from a branch on blazium"},
		{rc, "head", "Read a remote branch commit without cloning"},
		{rc, "push", "Push allowed commits without force"},
	} {
		c := &cobra.Command{Use: spec.use, Short: spec.help, RunE: sourceCommand, Args: cobra.NoArgs}
		switch c.Name() {
		case "login":
			c.Flags().Bool("device", false, "Show the code without opening a browser")
			c.Flags().String("name", "Chauffeur", "Device label shown during approval")
		case "clone":
			c.Args = cobra.MaximumNArgs(1)
		case "pull", "head":
			c.Flags().String("branch", "main", "Source branch")
		case "push":
			c.Flags().String("branch", "main", "Destination branch")
		}
		spec.parent.AddCommand(c)
	}
	credential := &cobra.Command{Use: "git-credential", Hidden: true, Args: cobra.ExactArgs(1), RunE: sourceCommand}
	credential.Flags().Bool("automation", false, "Require a per-game automation token")
	rootCmd.AddCommand(ac, rc, credential)
}
