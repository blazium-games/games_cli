package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

type setupReceipt struct {
	OK     bool   `json:"ok"`
	ID     string `json:"id"`
	Build  string `json:"build_id"`
	Origin string `json:"origin"`
}

func sendSetupTest(ctx context.Context, base, app, build string) (setupReceipt, error) {
	var receipt setupReceipt
	if err := checkServiceURL(base); err != nil {
		return receipt, err
	}
	if !crashIDRe.MatchString(app) || build == "" || len(build) > 64 || strings.ContainsAny(build, "\r\n") {
		return receipt, usageErrorf("copy --app-id and --build-id from the game's Builds page")
	}
	// Send only public IDs. A setup marker must never use deploy credentials or include files.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/public/crashes", strings.NewReader(`{"editor_test":true,"anonymous":true,"has_dump":false,"has_log":false}`))
	if err != nil {
		return receipt, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-App-Id", app)
	req.Header.Set("X-Build-Id", build)
	client := newHTTPClient()
	client.Timeout = 20 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return receipt, &networkError{err: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil {
		return receipt, &networkError{err: err}
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		var answer struct {
			Error struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &answer)
		msg := "setup report refused"
		switch {
		case answer.Error.Code == 4033:
			msg = "reporting is disabled for this project or session"
		case resp.StatusCode == 403:
			msg = "check the app and build IDs on the game's Builds page"
		case resp.StatusCode == 429:
			msg = "wait before retrying and check Crashes > Daily limits"
		}
		return receipt, &apiError{Status: resp.StatusCode, Code: answer.Error.Code, Message: msg}
	}
	if len(raw) > 65536 || json.Unmarshal(raw, &receipt) != nil || !receipt.OK || !crashIDRe.MatchString(receipt.ID) || receipt.Origin != "test" || receipt.Build == "" {
		return setupReceipt{}, fmt.Errorf("the service did not confirm a setup test receipt")
	}
	return receipt, nil
}

func newCrashTestCmd() *cobra.Command {
	var app, build string
	cmd := &cobra.Command{
		Use: "test", Short: "Check crash reporting without crashing the game",
		Long:    "Send one anonymous setup marker with public IDs. No deploy key, player data or files are sent. This checks the connection only. Use a registered build ID from Builds.",
		Example: "  chauffeur crashes test --app-id GAME_UID --build-id BUILD_UID --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			receipt, err := sendSetupTest(cmd.Context(), strings.TrimSpace(viper.GetString("url")), strings.TrimSpace(app), strings.TrimSpace(build))
			if err != nil {
				return err
			}
			if jsonOutput {
				return emit(receipt)
			}
			logf("Received setup test %s. Check Crashes > Single reports > Setup tests.\n", receipt.ID)
			if strings.HasPrefix(receipt.Build, "unregistered:") {
				logln("This build is not registered. Register it before checking symbols.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&app, "app-id", os.Getenv("BLAZIUM_GAMES_APP_ID"), "Public game ID (BLAZIUM_GAMES_APP_ID)")
	cmd.Flags().StringVar(&build, "build-id", os.Getenv("BLAZIUM_GAMES_BUILD_ID"), "Public build ID (BLAZIUM_GAMES_BUILD_ID)")
	return cmd
}
