package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// Personal upload login (#500): chauffeur login --game <uid or vanity> runs a
// device-code approval in the browser and saves the resulting key for that
// exact --game in the user's config directory. Only chauffeur addfiles
// --existing-test-build reads it, only for an explicit --game with no other
// credentials, and only toward the default production services.

const (
	loginStartPath   = "/public/upload-login/start"
	loginPollPath    = "/public/upload-login/poll"
	loginApproveURL  = "https://blazium.games/account/upload-login"
	loginMaxBody     = 64 << 10
	loginMaxFile     = 16 << 10
	loginMaxWait     = 15 * time.Minute
	loginMaxInterval = 60 * time.Second
	loginMaxFailures = 5
	loginDefaultName = "chauffeur"
	loginFileVersion = 1
	loginStoreFolder = "chauffeur"
)

var (
	loginGameRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	loginUUIDRe     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	loginUserCodeRe = regexp.MustCompile(`^[A-Z2-7]{8}$`)
	loginOpaqueRe   = regexp.MustCompile(`^[\x21-\x7e]{16,512}$`)
	loginTokenRe    = regexp.MustCompile(`^[\x21-\x7e]{8,512}[\x21-\x7e]{0,512}$`)
)

// Seams for tests: the config directory, clock, sleep, browser, HTTP client and
// secret protection can all be replaced, so tests never touch a real profile,
// browser or network.
var (
	loginConfigDir    = os.UserConfigDir
	loginNow          = time.Now
	loginSleep        = sleepContext
	loginOpenBrowser  = openBrowserURL
	loginHTTPClient   = newLoginHTTPClient
	loginUploadClient = NewClient
	loginSecrets      = platformLoginProtector()
)

var (
	errNoUploadLogin = errors.New("no saved upload login")
	errLoginRedirect = errors.New("redirects are not followed for upload logins")
	errLoginCanceled = &usageError{msg: "login canceled; nothing was saved"}
)

// loginProtector seals the saved key at rest: Windows DPAPI for the current
// user, or plain bytes in a 0600 file elsewhere. entropy binds a sealed blob
// to one --game.
type loginProtector struct {
	kind      string
	protect   func(plain, entropy []byte) ([]byte, error)
	unprotect func(blob, entropy []byte) ([]byte, error)
}

const savedLoginHelp = `Run chauffeur login --game <uid or vanity> to approve this computer in your
browser. Enter the eight-character code shown by your own CLI. Upload native
files to a prepared dev or beta build with
chauffeur addfiles --existing-test-build --game <same id> --channel dev --asset addfiles.yml
Use the default service URLs. Omit --access, --secret, --secret-stdin and
BLAZIUM_ACCESS_TOKEN, BLAZIUM_SECRET_KEY, BLAZIUM_BEARER_TOKEN and BLAZIUM_GAME_UID.
chauffeur logout --game <id> erases it.`

const loginEndKeyNote = "This erases only the local copy. To revoke the key, open Manage upload devices for this project on blazium.games and confirm Revoke access."

var loginCmd = &cobra.Command{
	Use:   "login --game <uid or vanity>",
	Short: "Approve this computer in the browser and save a personal upload login for one project",
	Long: `Approve this computer for one project in your browser, then save a personal
upload key for it on this computer.

chauffeur displays an eight-character code and opens
https://blazium.games/account/upload-login unless you pass --no-browser.
Sign in with your own contributor or class account. Enter the code from this
terminal and check the project, owner and device before approving.
Never approve a code someone else gave you.
Choose dev, beta or both. These personal keys cannot release to stable.
Project owners use their existing deploy key.

The key is saved for the exact --game you typed, in your user config directory
(a chauffeur folder), never in the project directory. On Windows it is sealed
with DPAPI for your user. Elsewhere it is a 0600 file in a 0700 folder. It is
never printed.

For assigned class games, open Manage upload devices once the key is saved.
Prepare a main game test build there. On other projects ask the owner for a
prepared build. To send native files to the matching test build, use
chauffeur addfiles --existing-test-build --game <same id> --channel dev --asset addfiles.yml
Choose a channel you approved. Omit other credentials and BLAZIUM_GAME_UID.
The saved key only goes to the default Blazium services.

chauffeur login only talks to the default Blazium service, so --url, --upload,
BLAZIUM_API_URL and BLAZIUM_UPLOAD_URL are refused here. The wait ends when the
code expires (at most 15 minutes) or on Ctrl+C. Remove the saved key with
chauffeur logout --game <id>.`,
	Example: `  chauffeur login --game my-game --name "Lab laptop"
  chauffeur login --game my-game --no-browser`,
	Args: cobra.NoArgs,
	RunE: runLoginCmd,
}

var logoutCmd = &cobra.Command{
	Use:   "logout --game <uid or vanity>",
	Short: "Erase the upload login saved on this computer for one project",
	Long: `Erase the upload login that chauffeur login saved on this computer for the
exact --game given. Other projects' saved logins are left alone.

To end access on the server, open Manage upload devices for this project on
blazium.games and confirm Revoke access. That leaves other devices connected.`,
	Example: `  chauffeur logout --game my-game`,
	Args:    cobra.NoArgs,
	RunE:    runLogoutCmd,
}

func init() {
	loginCmd.Flags().String("name", loginDefaultName, "Label for this computer's key, shown under Manage upload devices: 1-64 letters, digits, spaces or -_.'()#&+,")
	loginCmd.Flags().Bool("no-browser", false, "Print the approval page and separate code without opening a browser")
}

func runLoginCmd(cmd *cobra.Command, args []string) error {
	game, err := loginGameFlag(cmd)
	if err != nil {
		return err
	}
	name := loginDefaultName
	if fl := cmd.Flags().Lookup("name"); fl != nil && fl.Changed {
		name = fl.Value.String()
	}
	if err := validateLoginName(name); err != nil {
		return err
	}
	if loginCustomServices(cmd) {
		return usageErrorf("chauffeur login only talks to the default Blazium service; remove --url, --upload, BLAZIUM_API_URL and BLAZIUM_UPLOAD_URL")
	}
	noBrowser, _ := cmd.Flags().GetBool("no-browser")
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	res, err := runUploadLogin(ctx, game, name, !noBrowser)
	if err != nil {
		return err
	}
	if jsonOutput {
		return emit(map[string]any{
			"ok":         true,
			"game":       res.Game,
			"game_id":    res.GameID,
			"name":       res.Name,
			"expires_at": res.ExpiresAt,
		})
	}
	logf("\nUpload login saved for %s (game %s), valid until %s.\n", res.Game, res.GameID, res.ExpiresAt)
	logf("Use chauffeur addfiles --existing-test-build --game %s with the approved dev or beta channel and no other credentials.\n", res.Game)
	logf("Remove it with: chauffeur logout --game %s\n", res.Game)
	return nil
}

func runLogoutCmd(cmd *cobra.Command, args []string) error {
	game, err := loginGameFlag(cmd)
	if err != nil {
		return err
	}
	removed, err := deleteUploadLogin(game)
	if err != nil {
		return err
	}
	if jsonOutput {
		return emit(map[string]any{"ok": true, "game": game, "removed": removed, "note": loginEndKeyNote})
	}
	if removed {
		logf("Erased the saved upload login for %s from this computer.\n", game)
	} else {
		logf("No saved upload login for %s on this computer.\n", game)
	}
	logf("%s\n", loginEndKeyNote)
	return nil
}

// loginGameFlag returns --game exactly as typed. Only the flag counts:
// BLAZIUM_GAME_UID never selects a saved login.
func loginGameFlag(cmd *cobra.Command) (string, error) {
	fl := cmd.Flags().Lookup("game")
	if fl == nil || !fl.Changed {
		return "", usageErrorf("--game is required: the project's uid or vanity name (BLAZIUM_GAME_UID is not used here)")
	}
	v := fl.Value.String()
	if err := validateLoginGame(v); err != nil {
		return "", err
	}
	return v, nil
}

func validateLoginGame(v string) error {
	if !loginGameRe.MatchString(v) {
		return usageErrorf("--game must be the project's uid or vanity name: 1-64 ASCII letters, digits, '-' or '_', starting with a letter or digit, given exactly (no spaces)")
	}
	return nil
}

func validateLoginName(v string) error {
	bad := usageErrorf("--name must be 1-64 letters, digits, spaces or -_.'()#&+, with no leading or trailing space")
	if v == "" || !utf8.ValidString(v) || utf8.RuneCountInString(v) > 64 || strings.TrimSpace(v) != v {
		return bad
	}
	for _, r := range v {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || strings.ContainsRune("-_.'()#&+,", r) {
			continue
		}
		return bad
	}
	return nil
}

func checkLoginBrowserURL(u string) error {
	if strings.HasPrefix(u, "https://blazium.games/edit/") && strings.HasSuffix(u, "/source") {
		game := strings.TrimSuffix(strings.TrimPrefix(u, "https://blazium.games/edit/"), "/source")
		if loginGameRe.MatchString(game) {
			return nil
		}
	}
	if u != loginApproveURL {
		return fmt.Errorf("refusing to open an unexpected URL")
	}
	return nil
}

// loginCustomServices reports whether any service URL differs from the
// built-in production URLs, from a flag, the environment or viper.
func loginCustomServices(cmd *cobra.Command) bool {
	for _, name := range []string{"url", "upload"} {
		if fl := cmd.Flags().Lookup(name); fl != nil && fl.Changed {
			return true
		}
	}
	for _, k := range []string{"BLAZIUM_API_URL", "BLAZIUM_UPLOAD_URL"} {
		if os.Getenv(k) != "" {
			return true
		}
	}
	return viper.GetString("url") != defaultAPIURL || viper.GetString("upload") != defaultUploadURL
}

// loginOtherCredentials reports whether any legacy credential source is in
// play. Any of them, even empty or invalid, keeps the saved login out.
func loginOtherCredentials(cmd *cobra.Command) bool {
	for _, name := range []string{"access", "secret"} {
		if fl := cmd.Flags().Lookup(name); fl != nil && fl.Changed {
			return true
		}
	}
	if fl := cmd.Flags().Lookup("secret-stdin"); fl != nil && fl.Changed && fl.Value.String() == "true" {
		return true
	}
	for _, k := range []string{"BLAZIUM_ACCESS_TOKEN", "BLAZIUM_SECRET_KEY", "BLAZIUM_BEARER_TOKEN"} {
		if os.Getenv(k) != "" {
			return true
		}
	}
	return viper.GetString("access") != "" || viper.GetString("secret") != "" || viper.GetString("bearer") != ""
}

// Only addfiles can use a saved login. An explicit --game selects it locally,
// without overriding a deploy key or sending credentials to a custom service.
func uploadClient(cmd *cobra.Command) (*Client, error) {
	fl := cmd.Flags().Lookup("game")
	if fl == nil || !fl.Changed || validateLoginGame(fl.Value.String()) != nil || loginOtherCredentials(cmd) {
		return deployClient(cmd)
	}
	game := fl.Value.String()
	if loginCustomServices(cmd) {
		client, err := deployClient(cmd)
		if err != nil && exitCode(err) == exitUsage && loginEntryExists(game) {
			return nil, usageErrorf("%s\n  hint: the saved upload login for --game %s is only sent to the default Blazium services, never to --url, --upload, BLAZIUM_API_URL or BLAZIUM_UPLOAD_URL", err.Error(), game)
		}
		return client, err
	}
	entry, creds, err := loadUploadLogin(game)
	if errors.Is(err, errNoUploadLogin) {
		if existing, _ := cmd.Flags().GetBool("existing-test-build"); existing {
			return nil, usageErrorf("no upload login is saved on this computer for --game %s. Run chauffeur login --game %s first, with the project written the same way", game, game)
		}
		return deployClient(cmd)
	}
	if err != nil {
		return nil, err
	}
	if existing, _ := cmd.Flags().GetBool("existing-test-build"); !existing {
		return nil, usageErrorf("a saved upload login needs addfiles --existing-test-build and a native dev or beta build created by the project owner")
	}
	logf("Using the saved upload login for %s (valid until %s)\n", game, entry.ExpiresAt)
	return savedLoginClient(creds), nil
}

// savedLoginClient talks only to the default services: redirects are refused,
// and credentials are never sent to any other origin.
func savedLoginClient(c loginCreds) *Client {
	client := loginUploadClient(defaultAPIURL, c.AccessToken, c.SecretKey)
	client.SetUploadURL(defaultUploadURL)
	client.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return errLoginRedirect }
	client.httpClient.Transport = &loginOriginGuard{base: client.httpClient.Transport, allowed: loginAllowedOrigins()}
	return client
}

type loginOriginGuard struct {
	base    http.RoundTripper
	allowed map[string]bool
}

func (g *loginOriginGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	origin := loginOrigin(req.URL)
	if !g.allowed[origin] {
		for _, h := range credentialHeaders {
			if req.Header.Get(h) != "" {
				if req.Body != nil {
					req.Body.Close()
				}
				return nil, fmt.Errorf("refusing to send the saved upload login to %s; it only goes to %s and %s", termSafe(origin), loginOriginOf(defaultAPIURL), loginOriginOf(defaultUploadURL))
			}
		}
	}
	return g.base.RoundTrip(req)
}

func loginOrigin(u *url.URL) string {
	if u == nil {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func loginOriginOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return loginOrigin(u)
}

func loginAllowedOrigins() map[string]bool {
	return map[string]bool{loginOriginOf(defaultAPIURL): true, loginOriginOf(defaultUploadURL): true}
}

// newLoginHTTPClient is short-lived and never follows redirects.
func newLoginHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:                 proxyForRequest,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errLoginRedirect },
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type loginEnvelope struct {
	Success *bool           `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// loginServerText makes a server message safe to print: scrub removed, at most
// 200 bytes, control characters escaped.
func loginServerText(msg, scrub string) string {
	if len(scrub) >= 4 {
		msg = strings.ReplaceAll(msg, scrub, "[redacted]")
	}
	if len(msg) > 200 {
		cut := 200
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "..."
	}
	return termSafe(msg)
}

// loginPost sends one unauthenticated JSON POST to a login or Git endpoint on
// the default API and returns the status and the envelope's data. scrub (the
// device code) is removed from every error.
func loginPost(ctx context.Context, client *http.Client, path string, body any, scrub string) (int, json.RawMessage, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to encode the request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, defaultAPIURL+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "chauffeur/"+version)
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, errLoginCanceled
		}
		if errors.Is(err, errLoginRedirect) {
			return 0, nil, &apiError{Message: "the server answered with a redirect, which chauffeur login does not follow"}
		}
		return 0, nil, &networkError{err: scrubError(err, scrub)}
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	buf, err := io.ReadAll(io.LimitReader(resp.Body, loginMaxBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return status, nil, errLoginCanceled
		}
		return status, nil, &networkError{err: fmt.Errorf("reading the response: %w", scrubError(err, scrub))}
	}
	if len(buf) > loginMaxBody {
		return status, nil, &apiError{Status: status, Message: "response is larger than 64 KB"}
	}
	var env loginEnvelope
	decodeErr := json.Unmarshal(buf, &env)
	if status == http.StatusTooManyRequests && strings.HasPrefix(path, "/public/source/") {
		code := 0
		if decodeErr == nil && env.Error != nil {
			code = env.Error.Code
		}
		return status, nil, gitRetryError(code, resp.Header.Get("Retry-After"))
	}
	if decodeErr != nil {
		msg := http.StatusText(status)
		if status < 400 {
			msg = "the server answered with something other than JSON"
		}
		return status, nil, &apiError{Status: status, Message: msg}
	}
	if status < 200 || status >= 300 || (env.Success != nil && !*env.Success) || env.Error != nil {
		ae := &apiError{Status: status}
		if env.Error != nil {
			ae.Code, ae.Message = env.Error.Code, loginServerText(env.Error.Message, scrub)
		}
		return status, nil, ae
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return status, nil, &apiError{Status: status, Message: "the response has no data"}
	}
	return status, env.Data, nil
}

type loginStartData struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	ExpiresIn  int    `json:"expires_in"`
	Interval   int    `json:"interval"`
}

type loginPollData struct {
	Status      string `json:"status"`
	GameID      string `json:"game_id"`
	AccessToken string `json:"access_token"`
	SecretKey   string `json:"secret_key"`
	ExpiresAt   string `json:"expires_at"`
}

type uploadLoginResult struct {
	Game      string
	GameID    string
	Name      string
	ExpiresAt string
}

// runUploadLogin runs the device-code flow and saves the approved key. The
// device code and the key never reach the output.
func runUploadLogin(ctx context.Context, game, name string, browser bool) (*uploadLoginResult, error) {
	if err := validateLoginGame(game); err != nil {
		return nil, err
	}
	if err := validateLoginName(name); err != nil {
		return nil, err
	}
	// The service hands out an approved key only once, so find out first that it
	// can be saved.
	if _, err := loginStoreDir(true); err != nil {
		return nil, err
	}
	client := loginHTTPClient()
	status, data, err := loginPost(ctx, client, loginStartPath, map[string]string{"game_id": game, "name": name}, "")
	if err != nil {
		return nil, err
	}
	var start loginStartData
	if err := json.Unmarshal(data, &start); err != nil {
		return nil, &apiError{Status: status, Message: "the login start response is not in the expected shape"}
	}
	if !loginOpaqueRe.MatchString(start.DeviceCode) || !loginUserCodeRe.MatchString(start.UserCode) ||
		start.ExpiresIn < 30 || start.ExpiresIn > 3600 || start.Interval < 0 || start.Interval > 60 {
		return nil, &apiError{Status: status, Message: "the login start response has an invalid device code, user code, expiry or interval"}
	}
	deviceCode, userCode := start.DeviceCode, start.UserCode
	start.DeviceCode = ""
	interval := time.Duration(start.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	wait := time.Duration(start.ExpiresIn) * time.Second
	if wait > loginMaxWait {
		wait = loginMaxWait
	}
	deadline := loginNow().Add(wait)
	logf("Open %s and enter the eight-character code shown here:\n\n    %s\n\n", loginApproveURL, userCode)
	logf("Only approve a code you started yourself, here. Never approve a code someone else gave you. They would be able to upload to this project.\n")
	logf("Choose dev, beta or both for project %s. The key cannot upload to stable.\n", game)
	if browser {
		if err := loginOpenBrowser(loginApproveURL); err != nil {
			logf("Could not open a browser. Open the link above yourself.\n")
		} else {
			logf("Opened the page in your browser. If it did not appear, open the link above.\n")
		}
	}
	logf("Waiting for approval (up to %d minutes; Ctrl+C cancels)...\n", int((wait+time.Minute-1)/time.Minute))

	failures := 0
	for {
		if err := loginSleep(ctx, interval); err != nil || ctx.Err() != nil {
			return nil, errLoginCanceled
		}
		if !loginNow().Before(deadline) {
			return nil, usageErrorf("the code was not approved in time; nothing was saved. Run chauffeur login again")
		}
		status, data, err := loginPost(ctx, client, loginPollPath, map[string]string{"device_code": deviceCode}, deviceCode)
		if err != nil {
			if err == errLoginCanceled {
				return nil, err
			}
			var ae *apiError
			var ne *networkError
			if errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests {
				interval += 5 * time.Second
				if interval > loginMaxInterval {
					interval = loginMaxInterval
				}
				continue
			}
			if errors.As(err, &ne) || (errors.As(err, &ae) && ae.Status >= 500) {
				failures++
				if failures >= loginMaxFailures {
					return nil, err
				}
				continue
			}
			return nil, err
		}
		failures = 0
		if status != http.StatusOK {
			return nil, &apiError{Status: status, Message: "unexpected status from the login poll; nothing was saved"}
		}
		var p loginPollData
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, &apiError{Status: status, Message: "the login poll response is not in the expected shape; nothing was saved"}
		}
		switch p.Status {
		case "pending", "denied":
			if p.AccessToken != "" || p.SecretKey != "" {
				return nil, &apiError{Status: status, Message: "the server sent credentials for a login that is not approved; nothing was saved"}
			}
			if p.Status == "denied" {
				return nil, &apiError{Status: status, Message: "the upload login was denied, has expired, or your access to the project changed; nothing was saved. If you approved it, look under Manage upload devices and revoke a device you do not use. Then run chauffeur login again"}
			}
		case "approved":
			return finishUploadLogin(game, name, &p)
		default:
			return nil, &apiError{Status: status, Message: "the login poll answered with an unknown status; nothing was saved"}
		}
	}
}

func finishUploadLogin(game, name string, p *loginPollData) (*uploadLoginResult, error) {
	defer func() { p.AccessToken, p.SecretKey = "", "" }()
	bad := func(what string) error {
		return &apiError{Status: http.StatusOK, Message: "the server approved the login but sent " + what + "; nothing was saved"}
	}
	if !loginGameRe.MatchString(p.GameID) {
		return nil, bad("an invalid game_id")
	}
	if loginUUIDRe.MatchString(game) && !strings.EqualFold(game, p.GameID) {
		return nil, bad("a game_id that does not match --game")
	}
	if !strings.HasPrefix(p.AccessToken, "upl_") || !loginTokenRe.MatchString(p.AccessToken) || !loginTokenRe.MatchString(p.SecretKey) {
		return nil, bad("invalid credentials")
	}
	exp, err := time.Parse(time.RFC3339, p.ExpiresAt)
	if err != nil {
		return nil, bad("an invalid expires_at")
	}
	if !loginNow().Before(exp) {
		return nil, bad("a key that has already expired")
	}
	entry := &loginEntry{
		Version:   loginFileVersion,
		Game:      game,
		GameID:    p.GameID,
		Name:      name,
		API:       defaultAPIURL,
		Upload:    defaultUploadURL,
		SavedAt:   loginNow().UTC().Format(time.RFC3339),
		ExpiresAt: exp.UTC().Format(time.RFC3339),
	}
	if err := saveUploadLogin(entry, loginCreds{AccessToken: p.AccessToken, SecretKey: p.SecretKey}); err != nil {
		return nil, fmt.Errorf("could not save the upload login: %w. Its key still works on the server, so revoke this device under Manage upload devices", err)
	}
	return &uploadLoginResult{Game: game, GameID: entry.GameID, Name: name, ExpiresAt: entry.ExpiresAt}, nil
}

// loginEntry is one saved login file. Only Secret is sealed; the rest is
// metadata needed to decide, without unsealing, whether the entry applies.
type loginEntry struct {
	Version    int    `json:"version"`
	Game       string `json:"game"`
	GameID     string `json:"game_id"`
	Name       string `json:"name,omitempty"`
	API        string `json:"api"`
	Upload     string `json:"upload"`
	SavedAt    string `json:"saved_at"`
	ExpiresAt  string `json:"expires_at"`
	Protection string `json:"protection"`
	Secret     string `json:"secret"`
}

type loginCreds struct {
	AccessToken string `json:"access_token"`
	SecretKey   string `json:"secret_key"`
}

// loginFileName is one file per exact --game: a readable lowercase prefix plus
// a hash of the exact argument, so ids differing only in case never share a
// file on case-insensitive file systems.
func loginFileName(game string) string {
	sum := sha256.Sum256([]byte(game))
	return "upload-login-" + strings.ToLower(game) + "-" + hex.EncodeToString(sum[:8]) + ".json"
}

func loginEntropy(game string) []byte {
	return []byte("chauffeur upload login v1\x00" + game + "\x00" + defaultAPIURL)
}

func samePathName(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// loginSameDir compares by name and, when both exist, by identity, so an
// alias (symlinked temp dirs, 8.3 names) of the working directory still counts.
func loginSameDir(a, b string) bool {
	if samePathName(filepath.Clean(a), filepath.Clean(b)) {
		return true
	}
	sa, errA := os.Stat(a)
	sb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(sa, sb)
}

// loginStoreDir is <user config dir>/chauffeur, checked to be a private real
// directory. Without create, a missing directory (or no user config
// directory at all) means there is no saved login.
func loginStoreDir(create bool) (string, error) {
	base, err := loginConfigDir()
	if err != nil || base == "" || !filepath.IsAbs(base) {
		if !create {
			return "", errNoUploadLogin
		}
		if err == nil {
			err = errors.New("it is not an absolute path")
		}
		return "", usageErrorf("cannot find your user config directory for the upload login: %v", err)
	}
	base = filepath.Clean(base)
	dir := filepath.Join(base, loginStoreFolder)
	if wd, err := os.Getwd(); err == nil && (loginSameDir(wd, base) || loginSameDir(wd, dir)) {
		return "", usageErrorf("refusing to keep the upload login in the working directory %s", dir)
	}
	if create {
		if err := os.MkdirAll(base, 0o700); err != nil {
			return "", err
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	} else if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return "", errNoUploadLogin
	}
	if err := loginCheckPrivateDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func saveUploadLogin(entry *loginEntry, creds loginCreds) error {
	if err := validateLoginGame(entry.Game); err != nil {
		return err
	}
	dir, err := loginStoreDir(true)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(creds)
	if err != nil {
		return err
	}
	defer clear(plain)
	blob, err := loginSecrets.protect(plain, loginEntropy(entry.Game))
	if err != nil {
		return err
	}
	e := *entry
	e.Protection = loginSecrets.kind
	e.Secret = base64.StdEncoding.EncodeToString(blob)
	body, err := json.MarshalIndent(&e, "", "  ")
	if err != nil {
		return err
	}
	defer clear(body)
	return loginWriteAtomic(dir, loginFileName(entry.Game), body)
}

// loginWriteAtomic writes a private temp file in dir and renames it over the
// entry. A symlink at the entry is replaced, never written through.
func loginWriteAtomic(dir, name string, body []byte) (err error) {
	target := filepath.Join(dir, name)
	if st, lerr := os.Lstat(target); lerr == nil && st.IsDir() {
		return fmt.Errorf("refusing to replace %s: it is a directory", target)
	}
	f, err := os.CreateTemp(dir, ".upload-login-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err = loginPrivateFile(f); err != nil {
		return err
	}
	if _, err = f.Write(body); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = loginCheckPrivateDir(dir); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func loginUnusable(game, why string) error {
	return usageErrorf("the saved upload login for --game %s cannot be used: %s. Run chauffeur logout --game %s, then chauffeur login --game %s", game, why, game, game)
}

// loadUploadLogin reads the entry saved for exactly game. errNoUploadLogin
// means there is none; any other error means one exists but must not be used.
func loadUploadLogin(game string) (*loginEntry, loginCreds, error) {
	var none loginCreds
	if err := validateLoginGame(game); err != nil {
		return nil, none, errNoUploadLogin
	}
	dir, err := loginStoreDir(false)
	if err != nil {
		return nil, none, err
	}
	raw, err := loginReadPrivateFile(filepath.Join(dir, loginFileName(game)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, none, errNoUploadLogin
	}
	if err != nil {
		return nil, none, loginUnusable(game, err.Error())
	}
	defer clear(raw)
	var e loginEntry
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return nil, none, loginUnusable(game, "the file is not valid")
	}
	switch {
	case e.Version != loginFileVersion:
		return nil, none, loginUnusable(game, "it has an unknown version")
	case e.Game != game:
		return nil, none, loginUnusable(game, "it belongs to a different --game")
	case e.API != defaultAPIURL || e.Upload != defaultUploadURL:
		return nil, none, loginUnusable(game, "it was saved for other service URLs")
	case !loginGameRe.MatchString(e.GameID):
		return nil, none, loginUnusable(game, "its game_id is invalid")
	case e.Protection != loginSecrets.kind:
		return nil, none, loginUnusable(game, "it was protected another way")
	}
	exp, err := time.Parse(time.RFC3339, e.ExpiresAt)
	if err != nil {
		return nil, none, loginUnusable(game, "its expiry is invalid")
	}
	if !loginNow().Before(exp) {
		return nil, none, usageErrorf("the saved upload login for --game %s expired at %s; run chauffeur login --game %s again", game, e.ExpiresAt, game)
	}
	blob, err := base64.StdEncoding.DecodeString(e.Secret)
	e.Secret = ""
	if err != nil {
		return nil, none, loginUnusable(game, "its sealed key is not valid")
	}
	plain, err := loginSecrets.unprotect(blob, loginEntropy(game))
	if err != nil {
		return nil, none, loginUnusable(game, "its sealed key could not be opened for this user")
	}
	defer clear(plain)
	var c loginCreds
	dec = json.NewDecoder(bytes.NewReader(plain))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil || !strings.HasPrefix(c.AccessToken, "upl_") || !loginTokenRe.MatchString(c.AccessToken) || !loginTokenRe.MatchString(c.SecretKey) {
		return nil, none, loginUnusable(game, "its sealed key is not valid")
	}
	return &e, c, nil
}

func loginEntryExists(game string) bool {
	if validateLoginGame(game) != nil {
		return false
	}
	dir, err := loginStoreDir(false)
	if err != nil {
		return false
	}
	_, err = os.Lstat(filepath.Join(dir, loginFileName(game)))
	return err == nil
}

// deleteUploadLogin removes only the entry for exactly game. A symlink there is
// removed itself, never followed.
func deleteUploadLogin(game string) (bool, error) {
	if err := validateLoginGame(game); err != nil {
		return false, err
	}
	dir, err := loginStoreDir(false)
	if errors.Is(err, errNoUploadLogin) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	path := filepath.Join(dir, loginFileName(game))
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if st.IsDir() {
		return false, fmt.Errorf("refusing to remove %s: it is a directory", path)
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	return true, nil
}
