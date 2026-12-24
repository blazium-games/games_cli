package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// accountRequestTimeout limits one settings request. These are small JSON
// bodies, so the two-hour upload limit would only hide a stuck connection.
const accountRequestTimeout = time.Minute

// accountClient signs in as a person, for game settings the service never lets
// a deploy key change. It returns the client and the game it works on.
// A deploy key that is also set is ignored, not used as a fallback.
func accountClient(cmd *cobra.Command, action, scope string) (*Client, string, error) {
	client, game, err := signedInClient(cmd, action, scope)
	if err == nil && game == "" {
		return nil, "", usageErrorf("the game is missing: pass --game or set BLAZIUM_GAME_UID to the game's UID")
	}
	return client, game, err
}

// signedInClient is accountClient for a command that can do without a game.
func signedInClient(cmd *cobra.Command, action, scope string) (*Client, string, error) {
	bearer := strings.TrimSpace(os.Getenv("BLAZIUM_BEARER_TOKEN"))
	if bearer == "" {
		return nil, "", usageErrorf("%s needs %s. Nothing was sent", action, accountLogin(scope))
	}
	game := strings.TrimSpace(viper.GetString("game_uid"))
	base := strings.TrimSpace(viper.GetString("url"))
	// analytics sync had its own --api-url before it read --url.
	if f := cmd.Flags().Lookup("api-url"); f != nil && f.Changed {
		base = f.Value.String()
	}
	if err := checkServiceURL(base); err != nil {
		return nil, "", err
	}
	client := NewBearerClient(base, bearer, game)
	client.httpClient.Timeout = accountRequestTimeout
	return client, game, nil
}

func accountLogin(scope string) string {
	return "BLAZIUM_BEARER_TOKEN set to a developer login token, or to an API key from https://blazium.games/settings/mcp with the " + scope + " scope. A deploy key cannot do this"
}

func gameSettingsPath(game, section string) string {
	return "/private/games/" + url.PathEscape(game) + "/" + section
}

// putSettings sends a PUT that replaces what it names, so sending it again
// after a lost answer or a server error is safe.
func putSettings(c *Client, path string, body any) (*APIResponse, error) {
	resp, err := retrySafely(func() (*APIResponse, error) { return c.PutJSON(path, body) })
	return resp, largeKeyHint(err, body)
}

// retrySafely repeats a request that is safe to send twice.
func retrySafely(send func() (*APIResponse, error)) (*APIResponse, error) {
	for attempt := 1; ; attempt++ {
		resp, err := send()
		if err == nil || attempt == 4 || !transient(err) {
			return resp, err
		}
		logf("%v\nTrying again (%d of 3)\n", err, attempt)
		time.Sleep(retryDelay(attempt))
	}
}

// largeKeyHint explains the 400 an API key gets for a large body, which the
// service only calls unreadable.
func largeKeyHint(err error, body any) error {
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest {
		return err
	}
	if raw, _ := json.Marshal(body); len(raw) <= keyBodyBytes {
		return err
	}
	return &loginError{err: err, hint: "an API key can send at most 8 KB in one request. If the file is right, use a developer login token"}
}

func transient(err error) bool {
	var ne *networkError
	var ae *apiError
	return errors.As(err, &ne) || (errors.As(err, &ae) && ae.retryable())
}

// signInHint adds which login the command needs when the service refused the
// one it got. Plan and validation errors already say what to change.
func signInHint(err error, action, scope string) error {
	var ae *apiError
	if errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403) {
		return &loginError{err: err, hint: action + " needs " + accountLogin(scope) + ". The account must own or administer the game"}
	}
	return err
}

type loginError struct {
	err  error
	hint string
}

func (e *loginError) Error() string { return e.err.Error() + "\n  hint: " + e.hint }
func (e *loginError) Unwrap() error { return e.err }
