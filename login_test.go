package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// TestMain points every upload-login seam at something harmless before any
// test runs: a throwaway config directory, a fake sealer, no browser and no
// network. Tests that need them install their own fakes on top.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "chauffeur-login-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	loginConfigDir = func() (string, error) { return dir, nil }
	loginSecrets = testLoginProtector()
	loginOpenBrowser = func(string) error { return errors.New("browsers are not opened in tests") }
	loginHTTPClient = func() *http.Client {
		c := newLoginHTTPClient()
		c.Transport = loginRoundTrip(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("the network is disabled in tests")
		})
		return c
	}
	loginUploadClient = func(base, token, secret string) *Client {
		c := NewClient(base, token, secret)
		c.httpClient.Transport = loginRoundTrip(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("the network is disabled in tests")
		})
		return c
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const (
	testLoginGame   = "my-game"
	testLoginGameID = "0f8c2a52-6c1e-4d7b-9a51-2f4e9d1b7c3a"
	testDeviceCode  = "device-code-SECRET-0123456789abcdef"
	testUserCode    = "ABCD2345"
	testLoginAccess = "upl_testOnly"
	testLoginSecret = "login-secret-KEY-9b1d-never-print"
	testLoginExpiry = "2027-01-21T12:00:00Z"
)

// testLoginProtector seals with an entropy tag and XOR so a saved file never
// holds the key in the clear, and a blob opens only for its own --game.
func testLoginProtector() loginProtector {
	return loginProtector{
		kind: "test",
		protect: func(plain, entropy []byte) ([]byte, error) {
			tag := sha256.Sum256(entropy)
			out := append([]byte(nil), tag[:8]...)
			for _, c := range plain {
				out = append(out, c^0x5a)
			}
			return out, nil
		},
		unprotect: func(blob, entropy []byte) ([]byte, error) {
			tag := sha256.Sum256(entropy)
			if len(blob) < 8 || !bytes.Equal(blob[:8], tag[:8]) {
				return nil, errors.New("wrong entropy")
			}
			out := make([]byte, len(blob)-8)
			for i, c := range blob[8:] {
				out[i] = c ^ 0x5a
			}
			return out, nil
		},
	}
}

type loginRoundTrip func(*http.Request) (*http.Response, error)

func (f loginRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func loginTestResponse(r *http.Request, code int, body string) *http.Response {
	h := http.Header{"Content-Type": {"application/json"}}
	if code >= 300 && code < 400 {
		h.Set("Location", "https://evil.example/steal")
	}
	return &http.Response{
		StatusCode:    code,
		Status:        fmt.Sprintf("%d %s", code, http.StatusText(code)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}
}

// fakeLoginService answers the two upload-login endpoints in process. Any
// other request fails the test.
type fakeLoginService struct {
	t         *testing.T
	start     func() (int, string)
	poll      func(n int) (int, string)
	pollErr   func(n int) error
	starts    int
	polls     int
	startBody map[string]string
	pollCodes []string
}

func (f *fakeLoginService) install(t *testing.T) {
	t.Helper()
	f.t = t
	old := loginHTTPClient
	loginHTTPClient = func() *http.Client {
		c := newLoginHTTPClient()
		c.Transport = loginRoundTrip(f.roundTrip)
		return c
	}
	t.Cleanup(func() { loginHTTPClient = old })
}

func (f *fakeLoginService) roundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost {
		f.t.Errorf("login request used %s", r.Method)
	}
	for _, h := range []string{"X-Access-Token", "X-Secret-Key", "Authorization", "X-Game-UID"} {
		if r.Header.Get(h) != "" {
			f.t.Errorf("login request carried %s", h)
		}
	}
	if r.Header.Get("Content-Type") != "application/json" {
		f.t.Errorf("content type = %q", r.Header.Get("Content-Type"))
	}
	var body map[string]string
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("request body is not a JSON object of strings: %v", err)
		}
	}
	switch r.URL.String() {
	case defaultAPIURL + loginStartPath:
		f.starts++
		f.startBody = body
		code, s := f.start()
		return loginTestResponse(r, code, s), nil
	case defaultAPIURL + loginPollPath:
		f.polls++
		f.pollCodes = append(f.pollCodes, body["device_code"])
		if f.pollErr != nil {
			if err := f.pollErr(f.polls); err != nil {
				return nil, err
			}
		}
		code, s := f.poll(f.polls)
		return loginTestResponse(r, code, s), nil
	}
	f.t.Errorf("unexpected request to %s", r.URL.Redacted())
	return nil, errors.New("unexpected request")
}

func loginStartBody(device, user string, expires, interval int) string {
	return fmt.Sprintf(`{"success":true,"data":{"device_code":%q,"user_code":%q,"expires_in":%d,"interval":%d}}`, device, user, expires, interval)
}

func loginStartOK() (int, string) {
	return http.StatusOK, loginStartBody(testDeviceCode, testUserCode, 600, 5)
}

func loginPollBody(status, gameID, access, secret, expires string) string {
	return fmt.Sprintf(`{"success":true,"data":{"status":%q,"game_id":%q,"access_token":%q,"secret_key":%q,"expires_at":%q}}`, status, gameID, access, secret, expires)
}

func loginPending() string { return loginPollBody("pending", "", "", "", "") }

func loginApproved() string {
	return loginPollBody("approved", testLoginGameID, testLoginAccess, testLoginSecret, testLoginExpiry)
}

type loginClock struct {
	now     time.Time
	sleeps  []time.Duration
	onSleep func(n int)
}

func useLoginClock(t *testing.T) *loginClock {
	t.Helper()
	c := &loginClock{now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	oldNow, oldSleep := loginNow, loginSleep
	loginNow = func() time.Time { return c.now }
	loginSleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.sleeps = append(c.sleeps, d)
		c.now = c.now.Add(d)
		if c.onSleep != nil {
			c.onSleep(len(c.sleeps))
		}
		return ctx.Err()
	}
	t.Cleanup(func() { loginNow, loginSleep = oldNow, oldSleep })
	return c
}

func useLoginDir(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	old := loginConfigDir
	loginConfigDir = func() (string, error) { return base, nil }
	t.Cleanup(func() { loginConfigDir = old })
	return base
}

func useLoginBrowser(t *testing.T, fail bool) *[]string {
	t.Helper()
	var opened []string
	old := loginOpenBrowser
	loginOpenBrowser = func(u string) error {
		opened = append(opened, u)
		if fail {
			return errors.New("no display")
		}
		return nil
	}
	t.Cleanup(func() { loginOpenBrowser = old })
	return &opened
}

func captureLoginOutput(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	oldOut, oldErr, oldJSON := stdout, stderr, jsonOutput
	stdout, stderr, jsonOutput = out, errOut, false
	t.Cleanup(func() { stdout, stderr, jsonOutput = oldOut, oldErr, oldJSON })
	return out, errOut
}

// loginTestCmd is a command with the global credential, URL and game flags
// plus login's own flags, wired to viper like rootCmd and initConfig. Every
// BLAZIUM_* variable the code reads is set from env (empty when missing).
func loginTestCmd(t *testing.T, env map[string]string, args ...string) *cobra.Command {
	t.Helper()
	for _, k := range []string{"BLAZIUM_ACCESS_TOKEN", "BLAZIUM_SECRET_KEY", "BLAZIUM_BEARER_TOKEN", "BLAZIUM_GAME_UID", "BLAZIUM_API_URL", "BLAZIUM_UPLOAD_URL"} {
		t.Setenv(k, env[k])
	}
	viper.Reset()
	t.Cleanup(func() {
		viper.Reset()
		pf := rootCmd.PersistentFlags()
		for _, name := range []string{"access", "secret", "url", "upload"} {
			viper.BindPFlag(name, pf.Lookup(name))
		}
		viper.BindPFlag("game_uid", pf.Lookup("game"))
	})
	cmd := &cobra.Command{Use: "test"}
	f := cmd.Flags()
	f.String("access", "", "")
	f.String("secret", "", "")
	f.Bool("secret-stdin", false, "")
	f.String("url", defaultAPIURL, "")
	f.String("upload", defaultUploadURL, "")
	f.String("game", "", "")
	f.String("name", loginDefaultName, "")
	f.Bool("no-browser", false, "")
	f.Bool("existing-test-build", false, "")
	f.String("asset", "", "")
	f.String("channel", "", "")
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"access", "secret", "url", "upload"} {
		viper.BindPFlag(name, f.Lookup(name))
	}
	viper.BindPFlag("game_uid", f.Lookup("game"))
	initConfig()
	return cmd
}

func assertNoLoginSecrets(t *testing.T, texts ...string) {
	t.Helper()
	for _, s := range texts {
		for _, secret := range []string{testDeviceCode, testLoginAccess, testLoginSecret} {
			if strings.Contains(s, secret) {
				t.Fatalf("a login secret leaked into: %q", strings.ReplaceAll(s, secret, "<SECRET>"))
			}
		}
	}
}

func assertNoSavedLogin(t *testing.T, game string) {
	t.Helper()
	if _, _, err := loadUploadLogin(game); !errors.Is(err, errNoUploadLogin) {
		t.Fatalf("expected no saved login for %s, got %v", game, err)
	}
}

func saveTestLogin(t *testing.T, game, expires string) {
	t.Helper()
	e := &loginEntry{
		Version: loginFileVersion, Game: game, GameID: testLoginGameID, Name: "Lab laptop",
		API: defaultAPIURL, Upload: defaultUploadURL, SavedAt: "2026-12-22T12:00:00Z", ExpiresAt: expires,
	}
	if err := saveUploadLogin(e, loginCreds{AccessToken: testLoginAccess, SecretKey: testLoginSecret}); err != nil {
		t.Fatal(err)
	}
}

func TestUploadLoginApprovedSavesPrivately(t *testing.T) {
	base := useLoginDir(t)
	clk := useLoginClock(t)
	out, errOut := captureLoginOutput(t)
	opened := useLoginBrowser(t, false)
	f := &fakeLoginService{start: loginStartOK, poll: func(n int) (int, string) {
		if n < 3 {
			return http.StatusOK, loginPending()
		}
		return http.StatusOK, loginApproved()
	}}
	f.install(t)

	res, err := runUploadLogin(context.Background(), testLoginGame, "Lab laptop", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Game != testLoginGame || res.GameID != testLoginGameID || res.Name != "Lab laptop" || res.ExpiresAt != testLoginExpiry {
		t.Fatalf("result = %+v", res)
	}
	if f.starts != 1 || len(f.startBody) != 2 || f.startBody["game_id"] != testLoginGame || f.startBody["name"] != "Lab laptop" {
		t.Fatalf("start calls = %d, body = %v", f.starts, f.startBody)
	}
	if f.polls != 3 {
		t.Fatalf("polls = %d, want 3", f.polls)
	}
	for _, c := range f.pollCodes {
		if c != testDeviceCode {
			t.Fatal("poll did not send the device code from start")
		}
	}
	if len(clk.sleeps) != 3 {
		t.Fatalf("sleeps = %v", clk.sleeps)
	}
	for _, d := range clk.sleeps {
		if d != 5*time.Second {
			t.Fatalf("sleeps = %v, want the server's 5s interval", clk.sleeps)
		}
	}
	wantURL := "https://blazium.games/account/upload-login"
	if len(*opened) != 1 || (*opened)[0] != wantURL {
		t.Fatalf("opened = %v", *opened)
	}
	text := out.String()
	if strings.Contains(text, wantURL+"?") || strings.Contains(text, wantURL+"#") {
		t.Fatal("the approval address must not contain the code")
	}
	for _, want := range []string{testUserCode, wantURL, "Never approve a code someone else gave you", "cannot upload to stable", "Ctrl+C"} {
		if !strings.Contains(text, want) {
			t.Fatalf("output lacks %q:\n%s", want, text)
		}
	}
	assertNoLoginSecrets(t, text, errOut.String())

	dir := filepath.Join(base, loginStoreFolder)
	path := filepath.Join(dir, loginFileName(testLoginGame))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertNoLoginSecrets(t, string(raw))
	entry, creds, err := loadUploadLogin(testLoginGame)
	if err != nil {
		t.Fatal(err)
	}
	if creds.AccessToken != testLoginAccess || creds.SecretKey != testLoginSecret {
		t.Fatal("the saved key does not round-trip")
	}
	if entry.Game != testLoginGame || entry.GameID != testLoginGameID || entry.Protection != "test" || entry.Secret != "" ||
		entry.API != defaultAPIURL || entry.Upload != defaultUploadURL || entry.ExpiresAt != testLoginExpiry {
		t.Fatalf("entry = %+v", entry)
	}
	names, err := os.ReadDir(dir)
	if err != nil || len(names) != 1 {
		t.Fatalf("store holds %d files (temp files left behind?), err = %v", len(names), err)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Fatalf("file mode = %04o, want 0600", st.Mode().Perm())
		}
		if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode = %04o, want 0700", st.Mode().Perm())
		}
	}
}

func TestUploadLoginNoBrowserPrintsAddressAndSeparateCode(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	out, _ := captureLoginOutput(t)
	opened := useLoginBrowser(t, false)
	f := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) { return http.StatusOK, loginApproved() }}
	f.install(t)
	if _, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, false); err != nil {
		t.Fatal(err)
	}
	if len(*opened) != 0 {
		t.Fatalf("--no-browser opened %v", *opened)
	}
	if !strings.Contains(out.String(), loginApproveURL) || !strings.Contains(out.String(), testUserCode) || strings.Contains(out.String(), "?code=") {
		t.Fatalf("the approval link was not printed:\n%s", out.String())
	}
	assertNoLoginSecrets(t, out.String())
}

func TestUploadLoginBrowserFailureFallsBackToLink(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	out, _ := captureLoginOutput(t)
	useLoginBrowser(t, true)
	f := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) { return http.StatusOK, loginApproved() }}
	f.install(t)
	if _, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Could not open a browser") || !strings.Contains(out.String(), loginApproveURL) ||
		!strings.Contains(out.String(), testUserCode) || strings.Contains(out.String(), "?code=") {
		t.Fatalf("output = %s", out.String())
	}
}

func TestUploadLoginDenied(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	out, errOut := captureLoginOutput(t)
	f := &fakeLoginService{start: loginStartOK, poll: func(n int) (int, string) {
		if n == 1 {
			return http.StatusOK, loginPending()
		}
		return http.StatusOK, loginPollBody("denied", "", "", "", "")
	}}
	f.install(t)
	_, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, false)
	if err == nil || !strings.Contains(err.Error(), "denied") || exitCode(err) != exitAPI {
		t.Fatalf("err = %v", err)
	}
	if f.polls != 2 {
		t.Fatalf("polls = %d", f.polls)
	}
	assertNoLoginSecrets(t, err.Error(), out.String(), errOut.String())
	assertNoSavedLogin(t, testLoginGame)
}

func TestUploadLoginTimesOut(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	captureLoginOutput(t)
	f := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) { return http.StatusOK, loginPending() }}
	f.install(t)
	_, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, false)
	if err == nil || !strings.Contains(err.Error(), "not approved in time") || strings.Contains(err.Error(), testUserCode) || exitCode(err) != exitUsage {
		t.Fatalf("err = %v", err)
	}
	if f.polls != 119 {
		t.Fatalf("polls = %d, want 119 (every 5s within 600s)", f.polls)
	}
	assertNoSavedLogin(t, testLoginGame)
}

func TestUploadLoginWaitIsBounded(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	captureLoginOutput(t)
	f := &fakeLoginService{
		start: func() (int, string) { return http.StatusOK, loginStartBody(testDeviceCode, testUserCode, 3600, 5) },
		poll:  func(int) (int, string) { return http.StatusOK, loginPending() },
	}
	f.install(t)
	if _, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, false); err == nil {
		t.Fatal("an unapproved login must end")
	}
	if want := int(loginMaxWait/(5*time.Second)) - 1; f.polls != want {
		t.Fatalf("polls = %d, want %d (the wait is capped at %s)", f.polls, want, loginMaxWait)
	}
}

func TestUploadLoginCanceled(t *testing.T) {
	useLoginDir(t)
	clk := useLoginClock(t)
	captureLoginOutput(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk.onSleep = func(n int) {
		if n == 3 {
			cancel()
		}
	}
	f := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) { return http.StatusOK, loginPending() }}
	f.install(t)
	_, err := runUploadLogin(ctx, testLoginGame, loginDefaultName, false)
	if err != errLoginCanceled {
		t.Fatalf("err = %v", err)
	}
	if f.polls != 2 {
		t.Fatalf("polls = %d, want 2", f.polls)
	}
	assertNoSavedLogin(t, testLoginGame)
}

func TestUploadLoginRejectsBadStartResponses(t *testing.T) {
	cases := []struct {
		name string
		code int
		body string
		want string
	}{
		{"lowercase user code", 200, loginStartBody(testDeviceCode, "abcd1234", 600, 5), "invalid device code, user code"},
		{"invalid digit", 200, loginStartBody(testDeviceCode, "ABCD1234", 600, 5), "invalid device code, user code"},
		{"short user code", 200, loginStartBody(testDeviceCode, "ABC123", 600, 5), "invalid device code, user code"},
		{"user code with symbol", 200, loginStartBody(testDeviceCode, "ABCD-123", 600, 5), "invalid device code, user code"},
		{"short device code", 200, loginStartBody("short", testUserCode, 600, 5), "invalid device code, user code"},
		{"device code with spaces", 200, loginStartBody("device code with spaces 0123", testUserCode, 600, 5), "invalid device code, user code"},
		{"no expiry", 200, loginStartBody(testDeviceCode, testUserCode, 0, 5), "invalid device code, user code"},
		{"expiry too long", 200, loginStartBody(testDeviceCode, testUserCode, 7200, 5), "invalid device code, user code"},
		{"interval too long", 200, loginStartBody(testDeviceCode, testUserCode, 600, 999), "invalid device code, user code"},
		{"negative interval", 200, loginStartBody(testDeviceCode, testUserCode, 600, -1), "invalid device code, user code"},
		{"wrong shape", 200, `{"success":true,"data":{"device_code":5}}`, "expected shape"},
		{"not json", 200, "<html>hello</html>", "something other than JSON"},
		{"no data", 200, `{"success":true}`, "no data"},
		{"success false", 200, `{"success":false,"error":{"code":4040,"message":"game not found"}}`, "game not found"},
		{"server error with control characters", 500, `{"success":false,"error":{"code":5000,"message":"boom\u001b[31m"}}`, `boom\u001b[31m`},
		{"too large", 200, loginStartBody(testDeviceCode, testUserCode, 600, 5) + strings.Repeat(" ", loginMaxBody), "larger than 64 KB"},
		{"redirect", 302, `{}`, "redirect"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useLoginDir(t)
			useLoginClock(t)
			out, errOut := captureLoginOutput(t)
			opened := useLoginBrowser(t, false)
			f := &fakeLoginService{
				start: func() (int, string) { return tc.code, tc.body },
				poll:  func(int) (int, string) { return http.StatusOK, loginApproved() },
			}
			f.install(t)
			_, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, true)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.ContainsRune(err.Error(), 0x1b) {
				t.Fatal("a control character reached the error")
			}
			if f.starts != 1 || f.polls != 0 || len(*opened) != 0 {
				t.Fatalf("starts = %d, polls = %d, opened = %v", f.starts, f.polls, *opened)
			}
			assertNoLoginSecrets(t, err.Error(), out.String(), errOut.String())
			assertNoSavedLogin(t, testLoginGame)
		})
	}
}

func TestUploadLoginRejectsBadApprovals(t *testing.T) {
	cases := []struct {
		name string
		game string
		code int
		body string
		want string
	}{
		{"pending with credentials", testLoginGame, 200, loginPollBody("pending", "", testLoginAccess, testLoginSecret, ""), "not approved"},
		{"denied with credentials", testLoginGame, 200, loginPollBody("denied", "", testLoginAccess, testLoginSecret, ""), "not approved"},
		{"missing secret", testLoginGame, 200, loginPollBody("approved", testLoginGameID, testLoginAccess, "", testLoginExpiry), "invalid credentials"},
		{"non-personal key", testLoginGame, 200, loginPollBody("approved", testLoginGameID, "wrong-kind", testLoginSecret, testLoginExpiry), "invalid credentials"},
		{"token with spaces", testLoginGame, 200, loginPollBody("approved", testLoginGameID, "bad token value", testLoginSecret, testLoginExpiry), "invalid credentials"},
		{"bad expiry", testLoginGame, 200, loginPollBody("approved", testLoginGameID, testLoginAccess, testLoginSecret, "tomorrow"), "invalid expires_at"},
		{"already expired", testLoginGame, 200, loginPollBody("approved", testLoginGameID, testLoginAccess, testLoginSecret, "2026-12-01T00:00:00Z"), "already expired"},
		{"bad game id", testLoginGame, 200, loginPollBody("approved", "../etc", testLoginAccess, testLoginSecret, testLoginExpiry), "invalid game_id"},
		{"game id mismatch", testLoginGameID, 200, loginPollBody("approved", "11111111-2222-4333-8444-555555555555", testLoginAccess, testLoginSecret, testLoginExpiry), "does not match --game"},
		{"unknown status", testLoginGame, 200, loginPollBody("maybe", "", "", "", ""), "unknown status"},
		{"poll error echoes device code", testLoginGame, 400, `{"success":false,"error":{"code":4100,"message":"bad device_code ` + testDeviceCode + `"}}`, "[redacted]"},
		{"poll not found", testLoginGame, 404, "nope", "Not Found"},
		{"poll accepted but not 200", testLoginGame, 202, loginApproved(), "unexpected status"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useLoginDir(t)
			useLoginClock(t)
			out, errOut := captureLoginOutput(t)
			f := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) { return tc.code, tc.body }}
			f.install(t)
			_, err := runUploadLogin(context.Background(), tc.game, loginDefaultName, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			assertNoLoginSecrets(t, err.Error(), out.String(), errOut.String())
			assertNoSavedLogin(t, tc.game)
		})
	}
}

func TestUploadLoginRetriesTransientPollErrors(t *testing.T) {
	useLoginDir(t)
	clk := useLoginClock(t)
	captureLoginOutput(t)
	f := &fakeLoginService{
		start: loginStartOK,
		poll: func(n int) (int, string) {
			switch n {
			case 1:
				return http.StatusServiceUnavailable, `{"success":false,"error":{"code":5000,"message":"busy"}}`
			case 2:
				return http.StatusTooManyRequests, `{"success":false,"error":{"code":4290,"message":"slow down"}}`
			}
			return http.StatusOK, loginApproved()
		},
		pollErr: func(n int) error {
			if n == 3 {
				return errors.New("connection reset")
			}
			return nil
		},
	}
	f.install(t)
	if _, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, false); err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}
	if fmt.Sprint(clk.sleeps) != fmt.Sprint(want) {
		t.Fatalf("sleeps = %v, want %v (429 slows polling down)", clk.sleeps, want)
	}
	if _, _, err := loadUploadLogin(testLoginGame); err != nil {
		t.Fatal(err)
	}
}

func TestUploadLoginGivesUpAfterRepeatedNetworkErrors(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	out, errOut := captureLoginOutput(t)
	f := &fakeLoginService{
		start:   loginStartOK,
		poll:    func(int) (int, string) { return http.StatusOK, loginApproved() },
		pollErr: func(int) error { return fmt.Errorf("proxy echoed %s", testDeviceCode) },
	}
	f.install(t)
	_, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, false)
	if err == nil || exitCode(err) != exitNetwork {
		t.Fatalf("err = %v", err)
	}
	if f.polls != loginMaxFailures {
		t.Fatalf("polls = %d, want %d", f.polls, loginMaxFailures)
	}
	assertNoLoginSecrets(t, err.Error(), out.String(), errOut.String())
	assertNoSavedLogin(t, testLoginGame)
}

func TestLoginCommandValidation(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	captureLoginOutput(t)
	useLoginBrowser(t, false)
	f := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) { return http.StatusOK, loginApproved() }}
	f.install(t)
	game := []string{"--game", testLoginGame}
	with := func(extra ...string) []string { return append(append([]string(nil), game...), extra...) }
	cases := []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"no game", nil, nil, "--game is required"},
		{"game only from env", map[string]string{"BLAZIUM_GAME_UID": testLoginGame}, nil, "--game is required"},
		{"empty game", nil, []string{"--game", ""}, "--game must be"},
		{"padded game", nil, []string{"--game", " my-game"}, "--game must be"},
		{"game with space", nil, []string{"--game", "my game"}, "--game must be"},
		{"dot dot", nil, []string{"--game", "../etc"}, "--game must be"},
		{"slash", nil, []string{"--game", "a/b"}, "--game must be"},
		{"backslash", nil, []string{"--game", `a\b`}, "--game must be"},
		{"leading dash", nil, []string{"--game=-game"}, "--game must be"},
		{"too long", nil, []string{"--game", strings.Repeat("a", 65)}, "--game must be"},
		{"non-ascii", nil, []string{"--game", "jeu-\u00e9"}, "--game must be"},
		{"empty name", nil, with("--name", ""), "--name must be"},
		{"padded name", nil, with("--name", " Lab laptop"), "--name must be"},
		{"newline in name", nil, with("--name", "Lab\nlaptop"), "--name must be"},
		{"bidi override in name", nil, with("--name", "Lab\u202elaptop"), "--name must be"},
		{"shell characters in name", nil, with("--name", "Lab;rm -rf"), "--name must be"},
		{"long name", nil, with("--name", strings.Repeat("n", 65)), "--name must be"},
		{"custom api flag", nil, with("--url", "https://api.example.test/api/v1"), "only talks to the default Blazium service"},
		{"upload flag even with the default", nil, with("--upload", defaultUploadURL), "only talks to the default Blazium service"},
		{"api env", map[string]string{"BLAZIUM_API_URL": "https://api.example.test/api/v1"}, game, "only talks to the default Blazium service"},
		{"upload env", map[string]string{"BLAZIUM_UPLOAD_URL": "https://up.example.test/api/v1"}, game, "only talks to the default Blazium service"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := runLoginCmd(loginTestCmd(t, tc.env, tc.args...), nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) || exitCode(err) != exitUsage {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if f.starts != 0 {
		t.Fatalf("invalid input reached the service %d times", f.starts)
	}
	if err := validateLoginName("Lab laptop (2nd) #3, Ana's & Bo+"); err != nil {
		t.Fatalf("a plain label was refused: %v", err)
	}
	if err := validateLoginGame(testLoginGameID); err != nil {
		t.Fatalf("a uid was refused: %v", err)
	}
}

func TestLoginCommandJSONOutput(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	out, errOut := captureLoginOutput(t)
	opened := useLoginBrowser(t, false)
	f := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) { return http.StatusOK, loginApproved() }}
	f.install(t)
	cmd := loginTestCmd(t, nil, "--game", testLoginGame, "--name", "Lab laptop", "--no-browser")
	jsonOutput = true
	if err := runLoginCmd(cmd, nil); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, out.String())
	}
	if got["ok"] != true || got["game"] != testLoginGame || got["game_id"] != testLoginGameID || got["name"] != "Lab laptop" || got["expires_at"] != testLoginExpiry {
		t.Fatalf("result = %v", got)
	}
	if !strings.Contains(errOut.String(), testUserCode) {
		t.Fatal("with --json the code and instructions go to stderr")
	}
	if len(*opened) != 0 {
		t.Fatal("--no-browser opened a browser")
	}
	assertNoLoginSecrets(t, out.String(), errOut.String())
}

func TestUploadClientUsesSavedLogin(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	out, errOut := captureLoginOutput(t)
	saveTestLogin(t, testLoginGame, testLoginExpiry)
	c, err := uploadClient(loginTestCmd(t, nil, "--game", testLoginGame, "--existing-test-build"))
	if err != nil {
		t.Fatal(err)
	}
	if c.accessToken != testLoginAccess || c.secretKey != testLoginSecret || c.bearerToken != "" {
		t.Fatal("the saved login was not used")
	}
	if c.baseURL != defaultAPIURL || c.uploadURL != defaultUploadURL {
		t.Fatalf("base = %s, upload = %s", c.baseURL, c.uploadURL)
	}
	if _, ok := c.httpClient.Transport.(*loginOriginGuard); !ok {
		t.Fatal("the saved login client must guard origins")
	}
	if c.httpClient.CheckRedirect == nil || c.httpClient.CheckRedirect(nil, nil) == nil {
		t.Fatal("the saved login client must refuse redirects")
	}
	if !strings.Contains(out.String(), "Using the saved upload login for "+testLoginGame) {
		t.Fatalf("output = %q", out.String())
	}
	assertNoLoginSecrets(t, out.String(), errOut.String())
}

// Exercise the real addfiles handler after an approved login. The transport
// records the destination, so this cannot contact either production service.
func TestUploadLoginExistingTestBuild(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	t.Chdir(t.TempDir())
	out, errOut := captureLoginOutput(t)
	svc := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) {
		return http.StatusOK, loginApproved()
	}}
	svc.install(t)
	if err := runLoginCmd(loginTestCmd(t, nil, "--game", testLoginGame, "--no-browser"), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("art.txt", []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	asset := writeYAML(t, `version: v1
spec: addfiles
asset:
  type: game
  version: 1.0.0
  os: windows
  arch: x86_64
  files:
    - file: art.txt
`)
	original := loginUploadClient
	t.Cleanup(func() { loginUploadClient = original })
	var channels []string
	loginUploadClient = func(base, token, secret string) *Client {
		c := NewClient(base, token, secret)
		c.httpClient.Transport = loginRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				defer r.Body.Close()
			}
			if r.Method != http.MethodPost || r.URL.String() != defaultUploadURL+"/tool/upload/files" {
				return nil, errors.New("unexpected operation")
			}
			if r.Header.Get("X-Access-Token") != testLoginAccess || r.Header.Get("X-Secret-Key") != testLoginSecret ||
				r.Header.Get("Authorization") != "" || r.Header.Get("X-Game-UID") != "" {
				t.Error("saved credential selection failed")
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				return nil, err
			}
			if r.FormValue("build_id") != "" || r.FormValue("version") != "1.0.0" || len(r.MultipartForm.File["file"]) != 1 {
				t.Error("expected an existing test target and one file")
			}
			channels = append(channels, r.FormValue("channel"))
			return loginTestResponse(r, 200, `{"success":true,"data":{"file_uid":"sample","build_id":"pinned","status":"clean"}}`), nil
		})
		return c
	}
	for _, channel := range []string{"dev", "beta"} {
		cmd := loginTestCmd(t, nil, "--game", testLoginGame, "--existing-test-build", "--channel", channel, "--asset", asset)
		if err := addfilesCmd.RunE(cmd, nil); err != nil {
			t.Fatalf("saved %s upload: %v", channel, err)
		}
	}
	if strings.Join(channels, ",") != "dev,beta" {
		t.Fatalf("unexpected routes: %v", channels)
	}
	for _, tc := range []struct {
		env  map[string]string
		args []string
	}{
		{nil, []string{"--game", testLoginGame}},
		{nil, []string{"--game", testLoginGame, "--existing-test-build", "--channel", "stable"}},
		{map[string]string{"BLAZIUM_GAME_UID": testLoginGame}, []string{"--existing-test-build", "--channel", "dev"}},
		{map[string]string{"BLAZIUM_GAME_UID": "other"}, []string{"--existing-test-build", "--game", testLoginGame, "--channel", "dev"}},
		{map[string]string{"BLAZIUM_BEARER_TOKEN": "test"}, []string{"--existing-test-build", "--game", testLoginGame, "--channel", "dev"}},
		{map[string]string{"BLAZIUM_ACCESS_TOKEN": testLoginAccess, "BLAZIUM_SECRET_KEY": testLoginSecret, "BLAZIUM_UPLOAD_URL": "http://127.0.0.1:1"}, []string{"--existing-test-build", "--game", testLoginGame, "--channel", "dev"}},
	} {
		cmd := loginTestCmd(t, tc.env, append(tc.args, "--asset", asset)...)
		if err := addfilesCmd.RunE(cmd, nil); err == nil || exitCode(err) != exitUsage || len(channels) != 2 {
			t.Errorf("expected a local refusal for %v", tc.args)
		}
	}
	assertNoLoginSecrets(t, out.String(), errOut.String())
}

func TestSavedLoginOriginGuard(t *testing.T) {
	var sent []string
	g := &loginOriginGuard{
		base: loginRoundTrip(func(r *http.Request) (*http.Response, error) {
			sent = append(sent, r.URL.String())
			return loginTestResponse(r, http.StatusOK, `{}`), nil
		}),
		allowed: loginAllowedOrigins(),
	}
	send := func(target string, creds bool) error {
		req, err := http.NewRequest(http.MethodPost, target, strings.NewReader("body"))
		if err != nil {
			t.Fatal(err)
		}
		if creds {
			req.Header.Set("X-Access-Token", testLoginAccess)
			req.Header.Set("X-Secret-Key", testLoginSecret)
		}
		resp, err := g.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}
	for _, ok := range []string{defaultAPIURL + "/tool/info", defaultUploadURL + "/tool/upload/files"} {
		if err := send(ok, true); err != nil {
			t.Fatalf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"https://evil.example/api/v1",
		"http://api.blazium.online/api/v1",
		"https://api.blazium.online:443/api/v1",
		"https://api.blazium.online.evil.example/api/v1",
		"https://blazium.games/account",
		"http://localhost:8080/api/v1",
	} {
		err := send(bad, true)
		if err == nil {
			t.Fatalf("credentials were sent to %s", bad)
		}
		assertNoLoginSecrets(t, err.Error())
	}
	if err := send("https://cdn.example/file", false); err != nil {
		t.Fatalf("a request without credentials must pass: %v", err)
	}
	if len(sent) != 3 {
		t.Fatalf("sent = %v", sent)
	}
}

func TestUploadClientLegacyCredentialsWin(t *testing.T) {
	cases := []struct {
		name       string
		env        map[string]string
		args       []string
		stdin      string
		wantToken  string
		wantSecret string
		wantBearer string
		wantErr    string
	}{
		{name: "env deploy key", env: map[string]string{"BLAZIUM_ACCESS_TOKEN": "env-tok", "BLAZIUM_SECRET_KEY": testSecret}, wantToken: "env-tok", wantSecret: testSecret},
		{name: "access flag", env: map[string]string{"BLAZIUM_SECRET_KEY": testSecret}, args: []string{"--access", "flag-tok"}, wantToken: "flag-tok", wantSecret: testSecret},
		{name: "secret flag alone", args: []string{"--secret", "flag-secret"}, wantErr: "access token is missing"},
		{name: "empty access flag", args: []string{"--access", ""}, wantErr: "access token is missing"},
		{name: "blank access env", env: map[string]string{"BLAZIUM_ACCESS_TOKEN": "  "}, wantErr: "access token is missing"},
		{name: "secret from stdin", env: map[string]string{"BLAZIUM_ACCESS_TOKEN": "env-tok"}, args: []string{"--secret-stdin"}, stdin: testSecret + "\n", wantToken: "env-tok", wantSecret: testSecret},
		{name: "bearer token", env: map[string]string{"BLAZIUM_BEARER_TOKEN": "dev-jwt"}, wantBearer: "dev-jwt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useLoginDir(t)
			useLoginClock(t)
			out, errOut := captureLoginOutput(t)
			saveTestLogin(t, testLoginGame, testLoginExpiry)
			if tc.stdin != "" {
				fakeStdin(t, tc.stdin)
			}
			c, err := uploadClient(loginTestCmd(t, tc.env, append([]string{"--game", testLoginGame}, tc.args...)...))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || exitCode(err) != exitUsage {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				assertNoLoginSecrets(t, err.Error(), out.String(), errOut.String())
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.accessToken != tc.wantToken || c.secretKey != tc.wantSecret || c.bearerToken != tc.wantBearer {
				t.Fatalf("token = %q, bearer = %q, secret ok = %v", c.accessToken, c.bearerToken, c.secretKey == tc.wantSecret)
			}
			if tc.wantBearer != "" && c.gameUID != testLoginGame {
				t.Fatalf("game uid = %q", c.gameUID)
			}
			if _, guarded := c.httpClient.Transport.(*loginOriginGuard); guarded {
				t.Fatal("explicit credentials must use the legacy client")
			}
			if strings.Contains(out.String(), "saved upload login") {
				t.Fatal("explicit credentials must not mention the saved login as used")
			}
			assertNoLoginSecrets(t, out.String(), errOut.String())
		})
	}
}

func TestUploadClientNeverUsesSavedLoginElsewhere(t *testing.T) {
	const legacy = "the deploy key access token is missing: set BLAZIUM_ACCESS_TOKEN (or --access)"
	const hint = "only sent to the default Blazium services"
	cases := []struct {
		name  string
		env   map[string]string
		args  []string
		exact bool
		want  string
	}{
		{"game only from env", map[string]string{"BLAZIUM_GAME_UID": testLoginGame}, nil, true, legacy},
		{"different case", nil, []string{"--game", "MY-GAME"}, true, legacy},
		{"other project", nil, []string{"--game", "other-game"}, true, legacy},
		{"padded game", nil, []string{"--game", " my-game"}, true, legacy},
		{"custom api flag", nil, []string{"--game", testLoginGame, "--url", "http://localhost:8080/api/v1"}, false, hint},
		{"custom upload flag", nil, []string{"--game", testLoginGame, "--upload", "https://uploader.example.test/api/v1"}, false, hint},
		{"api env even with the default", map[string]string{"BLAZIUM_API_URL": defaultAPIURL}, []string{"--game", testLoginGame}, false, hint},
		{"custom upload env", map[string]string{"BLAZIUM_UPLOAD_URL": "https://uploader.example.test/api/v1"}, []string{"--game", testLoginGame}, false, hint},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useLoginDir(t)
			useLoginClock(t)
			out, errOut := captureLoginOutput(t)
			saveTestLogin(t, testLoginGame, testLoginExpiry)
			c, err := uploadClient(loginTestCmd(t, tc.env, tc.args...))
			if c != nil || err == nil || exitCode(err) != exitUsage {
				t.Fatalf("client = %v, err = %v", c != nil, err)
			}
			if tc.exact && err.Error() != tc.want {
				t.Fatalf("legacy error changed: %q", err.Error())
			}
			if !tc.exact && (!strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "access token is missing")) {
				t.Fatalf("err = %v", err)
			}
			assertNoLoginSecrets(t, err.Error(), out.String(), errOut.String())
		})
	}
}

func TestUploadClientRefusesExpiredSavedLogin(t *testing.T) {
	useLoginDir(t)
	clk := useLoginClock(t)
	out, errOut := captureLoginOutput(t)
	saveTestLogin(t, testLoginGame, clk.now.Add(time.Hour).Format(time.RFC3339))
	clk.now = clk.now.Add(2 * time.Hour)
	c, err := uploadClient(loginTestCmd(t, nil, "--game", testLoginGame))
	if c != nil || err == nil || !strings.Contains(err.Error(), "expired") || !strings.Contains(err.Error(), "chauffeur login --game "+testLoginGame) {
		t.Fatalf("client = %v, err = %v", c != nil, err)
	}
	assertNoLoginSecrets(t, err.Error(), out.String(), errOut.String())
}

func TestLoadUploadLoginRefusesTamperedEntries(t *testing.T) {
	cases := []struct {
		name   string
		target string
		edit   func(m map[string]any)
		raw    string
		want   string
	}{
		{"copied to another project", "other-game", nil, "", "different --game"},
		{"copied and relabeled", "other-game", func(m map[string]any) { m["game"] = "other-game" }, "", "could not be opened"},
		{"other service", testLoginGame, func(m map[string]any) { m["api"] = "https://api.example.test/api/v1" }, "", "other service URLs"},
		{"other protection", testLoginGame, func(m map[string]any) { m["protection"] = "none" }, "", "protected another way"},
		{"unknown field", testLoginGame, func(m map[string]any) { m["extra"] = true }, "", "not valid"},
		{"bad game id", testLoginGame, func(m map[string]any) { m["game_id"] = "../x" }, "", "game_id is invalid"},
		{"bad expiry", testLoginGame, func(m map[string]any) { m["expires_at"] = "soon" }, "", "expiry is invalid"},
		{"garbage", testLoginGame, nil, "not json", "not valid"},
		{"too large", testLoginGame, nil, strings.Repeat(" ", loginMaxFile+1), "too large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := useLoginDir(t)
			useLoginClock(t)
			saveTestLogin(t, testLoginGame, testLoginExpiry)
			dir := filepath.Join(base, loginStoreFolder)
			body := []byte(tc.raw)
			if tc.raw == "" {
				raw, err := os.ReadFile(filepath.Join(dir, loginFileName(testLoginGame)))
				if err != nil {
					t.Fatal(err)
				}
				var m map[string]any
				if err := json.Unmarshal(raw, &m); err != nil {
					t.Fatal(err)
				}
				if tc.edit != nil {
					tc.edit(m)
				}
				if body, err = json.Marshal(m); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, loginFileName(tc.target)), body, 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err := loadUploadLogin(tc.target)
			if err == nil || errors.Is(err, errNoUploadLogin) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			assertNoLoginSecrets(t, err.Error())
		})
	}
}

func TestLoginStoreRefusesSymlinks(t *testing.T) {
	base := useLoginDir(t)
	useLoginClock(t)
	saveTestLogin(t, testLoginGame, testLoginExpiry)
	dir := filepath.Join(base, loginStoreFolder)
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, loginFileName("other-game"))
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	if _, _, err := loadUploadLogin("other-game"); err == nil || errors.Is(err, errNoUploadLogin) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a symlinked entry must be refused: %v", err)
	}

	saveTestLogin(t, "other-game", testLoginExpiry)
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatal("saving wrote through a symlink")
	}
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the symlink was not replaced by a regular file: %v", err)
	}

	os.Remove(link)
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if removed, err := deleteUploadLogin("other-game"); !removed || err != nil {
		t.Fatalf("removed = %v, err = %v", removed, err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "keep" {
		t.Fatal("logout removed or changed a symlink's target")
	}

	base2 := useLoginDir(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(base2, loginStoreFolder)); err != nil {
		t.Skipf("directory symlinks are not available: %v", err)
	}
	e := &loginEntry{Version: loginFileVersion, Game: testLoginGame, GameID: testLoginGameID, API: defaultAPIURL, Upload: defaultUploadURL, ExpiresAt: testLoginExpiry}
	if err := saveUploadLogin(e, loginCreds{AccessToken: testLoginAccess, SecretKey: testLoginSecret}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a symlinked store directory must be refused: %v", err)
	}
	if _, _, err := loadUploadLogin(testLoginGame); err == nil || errors.Is(err, errNoUploadLogin) {
		t.Fatalf("a symlinked store directory must be refused on load: %v", err)
	}
}

func TestLoginStoreUnixPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file modes")
	}
	base := useLoginDir(t)
	useLoginClock(t)
	saveTestLogin(t, testLoginGame, testLoginExpiry)
	dir := filepath.Join(base, loginStoreFolder)
	path := filepath.Join(dir, loginFileName(testLoginGame))
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadUploadLogin(testLoginGame); err == nil || !strings.Contains(err.Error(), "other users can access it") {
		t.Fatalf("a readable file must be refused: %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	saveTestLogin(t, testLoginGame, testLoginExpiry)
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %04o, want 0700", st.Mode().Perm())
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %04o, want 0600", st.Mode().Perm())
	}
}

// An approved key is handed out once. A store that cannot keep it must stop the
// login before anybody approves a code.
func TestUploadLoginChecksTheStoreFirst(t *testing.T) {
	base := useLoginDir(t)
	useLoginClock(t)
	captureLoginOutput(t)
	opened := useLoginBrowser(t, false)
	if err := os.WriteFile(filepath.Join(base, loginStoreFolder), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeLoginService{start: loginStartOK, poll: func(int) (int, string) { return http.StatusOK, loginApproved() }}
	f.install(t)
	if _, err := runUploadLogin(context.Background(), testLoginGame, loginDefaultName, true); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("err = %v", err)
	}
	if f.starts != 0 || f.polls != 0 || len(*opened) != 0 {
		t.Fatalf("starts = %d, polls = %d, opened = %v", f.starts, f.polls, *opened)
	}
}

// Without a saved login, a test upload must point at chauffeur login and not
// at the owner's deploy key.
func TestExistingTestBuildWithoutSavedLogin(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	captureLoginOutput(t)
	cmd := loginTestCmd(t, nil, "--game", testLoginGame, "--existing-test-build")
	c, err := uploadClient(cmd)
	if c != nil || err == nil || exitCode(err) != exitUsage || !strings.Contains(err.Error(), "chauffeur login --game "+testLoginGame) || strings.Contains(err.Error(), "BLAZIUM_ACCESS_TOKEN") {
		t.Fatalf("client = %v, err = %v", c != nil, err)
	}
}

func TestLoginStoreRefusesWorkingDirectory(t *testing.T) {
	base := useLoginDir(t)
	useLoginClock(t)
	t.Chdir(base)
	e := &loginEntry{Version: loginFileVersion, Game: testLoginGame, GameID: testLoginGameID, API: defaultAPIURL, Upload: defaultUploadURL, ExpiresAt: testLoginExpiry}
	if err := saveUploadLogin(e, loginCreds{AccessToken: testLoginAccess, SecretKey: testLoginSecret}); err == nil || !strings.Contains(err.Error(), "working directory") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(base, loginStoreFolder)); err == nil {
		t.Fatal("a store directory was created in the working directory")
	}
}

func TestLogoutErasesOnlyThatProject(t *testing.T) {
	useLoginDir(t)
	useLoginClock(t)
	out, errOut := captureLoginOutput(t)
	saveTestLogin(t, testLoginGame, testLoginExpiry)
	saveTestLogin(t, "other-game", testLoginExpiry)

	if err := runLogoutCmd(loginTestCmd(t, nil, "--game", testLoginGame), nil); err != nil {
		t.Fatal(err)
	}
	assertNoSavedLogin(t, testLoginGame)
	if _, _, err := loadUploadLogin("other-game"); err != nil {
		t.Fatalf("logout touched another project: %v", err)
	}
	if !strings.Contains(out.String(), "Erased the saved upload login for "+testLoginGame) || !strings.Contains(out.String(), "Manage upload devices") {
		t.Fatalf("output = %s", out.String())
	}

	out.Reset()
	if err := runLogoutCmd(loginTestCmd(t, nil, "--game", testLoginGame), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No saved upload login for "+testLoginGame) || !strings.Contains(out.String(), "Manage upload devices") {
		t.Fatalf("output = %s", out.String())
	}

	if err := runLogoutCmd(loginTestCmd(t, nil, "--game", "../x"), nil); err == nil || exitCode(err) != exitUsage {
		t.Fatalf("err = %v", err)
	}
	if err := runLogoutCmd(loginTestCmd(t, map[string]string{"BLAZIUM_GAME_UID": "other-game"}), nil); err == nil || !strings.Contains(err.Error(), "--game is required") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := loadUploadLogin("other-game"); err != nil {
		t.Fatalf("logout without --game touched a project: %v", err)
	}
	assertNoLoginSecrets(t, out.String(), errOut.String())
}

func TestLogoutWithoutStore(t *testing.T) {
	useLoginDir(t)
	out, _ := captureLoginOutput(t)
	if err := runLogoutCmd(loginTestCmd(t, nil, "--game", testLoginGame), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No saved upload login") {
		t.Fatalf("output = %s", out.String())
	}
}

func TestLoginFileNames(t *testing.T) {
	re := regexp.MustCompile(`^upload-login-[a-z0-9_-]{1,64}-[0-9a-f]{16}\.json$`)
	seen := map[string]string{}
	for _, game := range []string{"MyGame", "mygame", "MYGAME", testLoginGameID, "a", strings.Repeat("z", 64), "con", "nul"} {
		name := loginFileName(game)
		if !re.MatchString(name) {
			t.Fatalf("unsafe file name %q for %q", name, game)
		}
		if other, dup := seen[strings.ToLower(name)]; dup {
			t.Fatalf("%q and %q share a file name on case-insensitive file systems", game, other)
		}
		seen[strings.ToLower(name)] = game
	}
}

func TestOpenBrowserOnlyAcceptsTheApprovalURL(t *testing.T) {
	good := loginApproveURL
	if err := checkLoginBrowserURL(good); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"",
		good + "&next=https://evil.example",
		good + "?code=" + testUserCode,
		good + "#" + testUserCode,
		"http://blazium.games/account/upload-login",
		"https://evil.example/account/upload-login",
		"http://blazium.games/account/upload-login?code=" + testUserCode,
		"https://evil.example/account/upload-login?code=" + testUserCode,
		loginApproveURL + "?code=abcd1234",
		loginApproveURL + `?code=ABCD1234" & calc.exe`,
		loginApproveURL + "?code=ABCD1234\n",
		"file:///etc/passwd",
	} {
		if checkLoginBrowserURL(bad) == nil {
			t.Fatalf("accepted %q", bad)
		}
		if openBrowserURL(bad) == nil {
			t.Fatalf("openBrowserURL accepted %q", bad)
		}
	}
}

// The real sealer: plain bytes in a private file on unix, DPAPI on Windows.
// DPAPI uses the current user's keys, so on Windows it runs only on request.
func TestPlatformLoginProtector(t *testing.T) {
	p := platformLoginProtector()
	if runtime.GOOS == "windows" && os.Getenv("CHAUFFEUR_TEST_DPAPI") != "1" {
		t.Skip("set CHAUFFEUR_TEST_DPAPI=1 to exercise Windows DPAPI with the current user's keys")
	}
	plain := []byte(`{"access_token":"` + testLoginAccess + `","secret_key":"` + testLoginSecret + `"}`)
	blob, err := p.protect(plain, loginEntropy(testLoginGame))
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.unprotect(blob, loginEntropy(testLoginGame))
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("round trip failed: %v", err)
	}
	switch p.kind {
	case "dpapi":
		if bytes.Contains(blob, []byte(testLoginSecret)) {
			t.Fatal("DPAPI blob holds the secret in the clear")
		}
		if _, err := p.unprotect(blob, loginEntropy("other-game")); err == nil {
			t.Fatal("a DPAPI blob must open only for its own --game")
		}
	case "file-permissions":
	default:
		t.Fatalf("unknown protection %q", p.kind)
	}
}

func TestLoginHelpAndRegistration(t *testing.T) {
	for _, name := range []string{"login", "logout"} {
		cmd, _, err := rootCmd.Find([]string{name})
		if err != nil || cmd.Name() != name {
			t.Fatalf("chauffeur %s is not registered: %v", name, err)
		}
	}
	for name, long := range map[string]string{"root": rootCmd.Long, "addfiles": addfilesCmd.Long} {
		if !strings.Contains(long, "chauffeur login --game") || !strings.Contains(long, "chauffeur logout --game") {
			t.Fatalf("%s help does not explain the saved login", name)
		}
	}
	if strings.Contains(buildCmd.Long, "chauffeur login") || !strings.Contains(loginCmd.Long, "addfiles --existing-test-build --game") ||
		strings.Contains(loginCmd.Long, "?code=") || !strings.Contains(loginCmd.Long, "Enter the code") {
		t.Fatal("personal upload help needs the fixed approval page and existing-build selector")
	}
	if !strings.Contains(loginCmd.Long, "Never approve a code") || !strings.Contains(loginCmd.Long, "contributor or class account") || !strings.Contains(loginCmd.Long, "--no-browser") {
		t.Fatal("login help lacks the approval warning, scope or --no-browser")
	}
	if !strings.Contains(logoutCmd.Long, "Manage upload devices") {
		t.Fatal("logout help does not say how to end the key")
	}
	if loginCmd.Flags().Lookup("name") == nil || loginCmd.Flags().Lookup("no-browser") == nil || rootCmd.PersistentFlags().Lookup("game") == nil {
		t.Fatal("login flags are missing")
	}
}

func TestPersonalLoginInstructionsMatchContributorAccess(t *testing.T) {
	if !strings.Contains(addfilesCmd.Long, "Manage upload devices") || !strings.Contains(addfilesCmd.Long, "project owner must") || !strings.Contains(loginCmd.Long, "assigned class games") {
		t.Fatal("help must explain both class preparation and the owner path")
	}
	for _, fragment := range []string{"Sign in with your own contributor or class account", "Choose dev, beta or both", "cannot release to stable", "Project owners use their existing deploy key"} {
		if !strings.Contains(loginCmd.Long, fragment) {
			t.Errorf("missing %q", fragment)
		}
	}
	if strings.Contains(loginCmd.Long, "Sign in as the project owner") {
		t.Error("wrong login role")
	}
	if !strings.Contains(logoutCmd.Long, "Revoke") || !strings.Contains(loginEndKeyNote, "Revoke") {
		t.Error("missing server revocation instructions")
	}
}
