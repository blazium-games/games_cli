package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

type distributionFields struct{ App, Account, Key, File string }
type distributionSetting struct {
	Destination, Channel string
	Revision             uint
	Signing              *struct {
		Version      string
		Credential   bool
		Distribution *distributionFields
	}
}
type distributionDetails struct {
	App     string `json:"app"`
	Account string `json:"account,omitempty"`
	Key     string `json:"key,omitempty"`
	File    []byte `json:"file,omitempty"`
}
type distributionChange struct {
	Action      string               `json:"action"`
	Destination string               `json:"destination"`
	Channel     string               `json:"channel,omitempty"`
	Revision    uint                 `json:"revision"`
	Version     string               `json:"version"`
	Details     *distributionDetails `json:"distribution,omitempty"`
}

const distributionHelp = "Use a dedicated account with the minimum permissions for this game. Never enter your personal password or a two-factor code. We encrypt your details and credentials together. You can replace or remove them, but we won’t show them again."
const storeFileHelp = "Upload only the store API credential requested here. Keep app-signing keys separate."

var errInvalidDistribution = usageErrorf("Check the application details and credential format.")
var errMissingOwner = errors.New("BLAZIUM_BEARER_TOKEN · Game owner · Developer login")
var errStaleDistribution = usageErrorf("Check the application details and credential format. Run chauffeur delivery status before trying again.")

// This client intentionally has no deploy-key fallback, custom origins,
// redirects, retries or verbose response logging.
type distributionClient struct {
	token, game string
	transport   http.RoundTripper
}

func (c distributionClient) request(ctx context.Context, body *distributionChange, data any) error {
	method := http.MethodGet
	var reader io.Reader
	if body != nil {
		method = http.MethodPost
		raw, err := json.Marshal(body)
		if err != nil {
			return errInvalidDistribution
		}
		defer clear(raw)
		reader = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, defaultAPIURL+gameSettingsPath(c.game, "deliveries"), reader)
	if err != nil {
		return errInvalidDistribution
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{Transport: c.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return &networkError{err: errors.New("run chauffeur delivery status before trying again")}
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 401, 403, 404:
		return errMissingOwner
	case 400, 409:
		return &apiError{Status: res.StatusCode, Message: errStaleDistribution.Error()}
	case 200:
	default:
		return &apiError{Status: res.StatusCode}
	}
	const limit = 256 << 10
	buf, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	defer clear(buf)
	var env struct {
		Success bool
		Data    json.RawMessage
	}
	if err != nil || len(buf) > limit || json.Unmarshal(buf, &env) != nil || !env.Success || json.Unmarshal(env.Data, data) != nil {
		return errStaleDistribution
	}
	return nil
}

func (c distributionClient) current(ctx context.Context, dest, channel string) (distributionSetting, error) {
	var view struct {
		Game     string
		Managed  bool
		Settings []distributionSetting
	}
	var result distributionSetting
	if err := c.request(ctx, nil, &view); err != nil {
		return result, err
	}
	if view.Game != c.game || !view.Managed {
		return result, errStaleDistribution
	}
	for _, s := range view.Settings {
		if s.Destination != dest {
			continue
		}
		if result.Revision != 0 || s.Channel != channel || s.Revision == 0 || s.Signing == nil || s.Signing.Distribution == nil || s.Signing.Distribution.App == "" {
			return distributionSetting{}, errStaleDistribution
		}
		result = s
	}
	if result.Revision == 0 {
		return result, usageErrorf("Save a preview for this destination and channel in Managed delivery first.")
	}
	return result, nil
}

func newDeliveryCommand() *cobra.Command {
	group := &cobra.Command{Use: "delivery", Short: "Distribution account", Long: distributionHelp + "\n\n" + storeFileHelp + "\n\nBLAZIUM_BEARER_TOKEN · Game owner · Developer login"}
	for _, op := range []struct{ name, short string }{{"status", "Application details"}, {"push", "Save distribution settings"}, {"remove", "Remove distribution settings"}} {
		cmd := &cobra.Command{Use: op.name + " DESTINATION", Short: op.short, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error { return runDistribution(cmd, args[0], nil) }}
		cmd.Flags().String("channel", "", "Channel (dev, alpha, beta, stable)")
		if op.name == "push" {
			cmd.Flags().String("app-id", "", "App ID, package name or bundle ID")
			cmd.Flags().String("account-id", "", "Issuer ID, tenant ID, service account ID or client ID")
			cmd.Flags().String("key-id", "", "Key ID or client ID")
			cmd.Flags().String("credential-file", "", "Credential file · "+storeFileHelp)
			cmd.Flags().Bool("replace", false, "Replace distribution settings")
		}
		if op.name == "remove" {
			cmd.Flags().Bool("confirm", false, "I understand what will be removed.")
		}
		group.AddCommand(cmd)
	}
	return group
}

func runDistribution(cmd *cobra.Command, dest string, transport http.RoundTripper) error {
	game := strings.TrimSpace(viper.GetString("game_uid"))
	token := strings.TrimSpace(os.Getenv("BLAZIUM_BEARER_TOKEN"))
	channel, _ := cmd.Flags().GetString("channel")
	if loginCustomServices(cmd) || !loginGameRe.MatchString(game) || !loginGameRe.MatchString(dest) || !loginTokenRe.MatchString(token) {
		return errMissingOwner
	}
	switch channel {
	case "dev", "alpha", "beta", "stable":
	default:
		return usageErrorf("--channel dev | alpha | beta | stable")
	}
	ctx := cmd.Context()
	c := distributionClient{token, game, transport}
	s, err := c.current(ctx, dest, channel)
	if err != nil {
		return err
	}
	fields := s.Signing.Distribution
	out := cmd.OutOrStdout()
	change := distributionChange{Destination: dest, Version: s.Signing.Version, Revision: s.Revision}
	switch cmd.Name() {
	case "status":
		if jsonOutput {
			return json.NewEncoder(out).Encode(map[string]any{"destination": dest, "channel": channel, "saved": s.Signing.Credential, "requirements": fields})
		}
		fmt.Fprintln(out, "Distribution account ·", dest, "·", channel)
		if s.Signing.Credential {
			fmt.Fprintln(out, "Saved, not verified with the platform. Nothing has been submitted.")
		} else {
			fmt.Fprintln(out, "No credential saved")
		}
		for _, item := range [][2]string{{"--app-id", fields.App}, {"--account-id", fields.Account}, {"--key-id", fields.Key}, {"--credential-file", fields.File}} {
			if item[1] != "" {
				fmt.Fprintln(out, item[0], termSafe(item[1]))
			}
		}
		if fields.File == "" {
			fmt.Fprintln(out, "This destination only needs application details here.")
		} else {
			fmt.Fprintln(out, storeFileHelp)
		}
		return nil
	case "push":
		replace, _ := cmd.Flags().GetBool("replace")
		if replace != s.Signing.Credential {
			if s.Signing.Credential {
				return usageErrorf("Replace distribution settings · --replace")
			}
			return errStaleDistribution
		}
		change.Action = "distribution"
		if replace {
			change.Action = "distribution-replace"
		}
		change.Channel = channel
		d := &distributionDetails{}
		d.App, _ = cmd.Flags().GetString("app-id")
		d.Account, _ = cmd.Flags().GetString("account-id")
		d.Key, _ = cmd.Flags().GetString("key-id")
		path, _ := cmd.Flags().GetString("credential-file")
		if d.App == "" || (d.Account == "") != (fields.Account == "") || (d.Key == "") != (fields.Key == "") || (path == "") != (fields.File == "") {
			return errInvalidDistribution
		}
		if path != "" {
			d.File, err = readDistributionFile(path, fields.File)
			if err != nil {
				return errInvalidDistribution
			}
			defer clear(d.File)
		}
		change.Details = d
	case "remove":
		confirm, _ := cmd.Flags().GetBool("confirm")
		if !confirm || !s.Signing.Credential {
			return usageErrorf("Remove distribution settings · --confirm")
		}
		change.Action = "forget"
	default:
		return errInvalidDistribution
	}
	var receipt struct{ Saved bool }
	if err = c.request(ctx, &change, &receipt); err != nil {
		return err
	}
	if !receipt.Saved {
		return errStaleDistribution
	}
	if jsonOutput {
		return json.NewEncoder(out).Encode(map[string]bool{"saved": change.Action != "forget", "submitted": false})
	}
	if change.Action == "forget" {
		fmt.Fprintln(out, "No credential saved")
	} else {
		fmt.Fprintln(out, "Distribution settings saved. Saved, not verified with the platform. Nothing has been submitted.")
	}
	return nil
}

func readDistributionFile(path, kind string) ([]byte, error) {
	ext := strings.ToLower(filepath.Ext(path))
	switch kind {
	case "Google Play service account JSON", "AppGallery service account JSON":
		if ext != ".json" {
			return nil, errInvalidDistribution
		}
	case "App Store Connect .p8":
		if ext != ".p8" {
			return nil, errInvalidDistribution
		}
	case "Galaxy Store RSA API key":
		if ext != ".pem" {
			return nil, errInvalidDistribution
		}
	case "Client secret", "App secret", "Catappult API key", "SideQuest webhook":
		if ext == ".p8" || ext == ".pem" || ext == ".p12" || ext == ".jks" || ext == ".json" || ext == ".pfx" {
			return nil, errInvalidDistribution
		}
	default:
		return nil, errInvalidDistribution
	}
	data, err := readStoreFile(path)
	if err != nil {
		return nil, errInvalidDistribution
	}
	if len(bytes.TrimSpace(data)) == 0 || bytes.IndexByte(data, 0) >= 0 || bytes.Contains(data, []byte("BEGIN CERTIFICATE")) ||
		(ext != ".json" && ext != ".p8" && ext != ".pem" && (bytes.Contains(data, []byte("PRIVATE KEY")) || bytes.ContainsAny(bytes.TrimSpace(data), " \t\r\n"))) {
		clear(data)
		return nil, errInvalidDistribution
	}
	// Reject mistaken files locally, before sending anything to the API.
	switch ext {
	case ".json":
		var fields map[string]string
		if json.Unmarshal(data, &fields) != nil || !strings.Contains(fields["private_key"], "PRIVATE KEY-----") ||
			(kind == "Google Play service account JSON" && (fields["type"] != "service_account" || fields["client_email"] == "" || fields["private_key_id"] == "")) ||
			(kind == "AppGallery service account JSON" && (fields["sub_account"] == "" || fields["key_id"] == "")) {
			clear(data)
			return nil, errInvalidDistribution
		}
	case ".pem", ".p8":
		block, rest := pem.Decode(bytes.TrimSpace(data))
		if block == nil || len(bytes.TrimSpace(rest)) != 0 || (block.Type != "PRIVATE KEY" && !(ext == ".pem" && block.Type == "RSA PRIVATE KEY")) {
			clear(data)
			return nil, errInvalidDistribution
		}
		clear(block.Bytes)
	}
	return data, nil
}
