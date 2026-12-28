package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

func init() {
	payCmd.Flags().String("user-token", "", "Account access token for Blazium API URLs (overrides BLAZIUM_USER_TOKEN)")
	payCmd.Flags().StringP("request", "X", http.MethodGet, "HTTP method (GET, POST, PUT)")
	payCmd.Flags().StringP("data", "d", "", "Optional request body string")
	payCmd.Flags().StringArrayP("header", "H", nil, "Extra request header as Name: Value")
	payCmd.Flags().String("method", "auto", "Preferred 402 protocol: auto, mpp, or x402")
	payCmd.Flags().String("key", "", "Local Solana keypair JSON path (defaults to ~/.blazium/solana.json)")
	payCmd.Flags().String("rpc", "", "Solana JSON-RPC URL")
	payCmd.Flags().Int64("max-cents", 0, "Refuse automatic payments above this cap in cents (0 disables)")
	payCmd.Flags().Bool("dry-run", false, "Inspect HTTP 402 quotes without signing or paying")
	payCmd.Flags().String("channel-id", "", "Existing Payment Channel UID to pay via an off-chain voucher")
	payCmd.Flags().Uint64("cumulative-atomic", 0, "Override cumulative voucher atomic amount when using --channel-id")
	payCmd.Flags().Uint64("nonce", 1, "Voucher nonce when using --channel-id")
	rootCmd.AddCommand(payCmd)

	channelsCmd.PersistentFlags().String("user-token", "", "Account access token (overrides BLAZIUM_USER_TOKEN). This is not a deploy key.")
	channelsListCmd.Flags().String("status", "", "Filter by channel status (open, settling, closed)")
	channelsOpenCmd.Flags().Int64("deposit-cents", 0, "Deposit amount in cents (at least 1)")
	channelsOpenCmd.Flags().String("scope", "sapi", "Channel scope: sapi or wallet")
	channelsOpenCmd.Flags().String("game-uid", "", "Target game UID when scope is sapi")
	channelsOpenCmd.Flags().String("payee", "", "Payee Solana address (defaults to server treasury)")
	channelsOpenCmd.Flags().String("tx", "", "Already-confirmed Solana deposit transaction signature")
	channelsOpenCmd.Flags().String("key", "", "Local Solana keypair path (defaults to ~/.blazium/solana.json)")
	channelsOpenCmd.Flags().String("rpc", "", "Solana JSON-RPC URL")
	channelsOpenCmd.Flags().Int64("ttl-hours", 168, "Channel expiry in hours (max 720)")

	channelsVoucherCmd.Flags().Uint64("cumulative-atomic", 0, "New cumulative atomic USDC units spent (1 USDC = 1,000,000)")
	channelsVoucherCmd.Flags().Uint64("nonce", 1, "Monotonically increasing voucher nonce")
	channelsVoucherCmd.Flags().String("resource", "", "Optional resource label bound to this voucher")
	channelsVoucherCmd.Flags().String("key", "", "Local Solana keypair path (defaults to ~/.blazium/solana.json)")
	channelsVoucherCmd.Flags().Bool("submit", true, "Submit the signed voucher to POST /private/channels/{uid}/voucher")
	_ = channelsVoucherCmd.MarkFlagRequired("cumulative-atomic")

	channelsCloseCmd.Flags().String("key", "", "Local Solana keypair path (optional)")

	channelsCmd.AddCommand(channelsListCmd, channelsShowCmd, channelsOpenCmd, channelsVoucherCmd, channelsCloseCmd)
	rootCmd.AddCommand(channelsCmd)
}

var payCmd = &cobra.Command{
	Use:   "pay <url>",
	Short: "Call an HTTP 402 MPP or x402 V2 endpoint and pay with Solana USDC or a channel voucher",
	Example: "  chauffeur pay https://api.blazium.online/api/v1/private/wallet/top-up/mpp -X POST -d '{\"amount_cents\":500}' --dry-run\n" +
		"  chauffeur pay https://sapi.blazium.online/v1/<game_uid>/shop --method mpp --max-cents 100\n" +
		"  chauffeur pay https://sapi.blazium.online/v1/<game_uid>/shop --channel-id ch_123 --nonce 2",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		reqMethod, _ := cmd.Flags().GetString("request")
		bodyStr, _ := cmd.Flags().GetString("data")
		headers, _ := cmd.Flags().GetStringArray("header")
		rail, _ := cmd.Flags().GetString("method")
		keyFlag, _ := cmd.Flags().GetString("key")
		rpcFlag, _ := cmd.Flags().GetString("rpc")
		maxCents, _ := cmd.Flags().GetInt64("max-cents")
		dryRun, _ := cmd.Flags().GetBool("dry-run")
		channelID, _ := cmd.Flags().GetString("channel-id")
		cumAtomic, _ := cmd.Flags().GetUint64("cumulative-atomic")
		nonce, _ := cmd.Flags().GetUint64("nonce")

		tok, _ := cmd.Flags().GetString("user-token")
		if strings.TrimSpace(tok) == "" {
			tok = strings.TrimSpace(os.Getenv("BLAZIUM_USER_TOKEN"))
		}
		keepAuth := false
		if tok != "" {
			if base := strings.TrimSpace(viper.GetString("url")); base != "" {
				if bu, err := url.Parse(base); err == nil {
					if tu, err2 := url.Parse(args[0]); err2 == nil && strings.EqualFold(bu.Host, tu.Host) && bu.Scheme == tu.Scheme {
						headers = append(headers, "Authorization: Bearer "+tok)
						keepAuth = true
					}
				}
			}
		}
		return executePayRequest(payRequestOptions{
			TargetURL:        args[0],
			Method:           reqMethod,
			Body:             bodyStr,
			Headers:          headers,
			Rail:             rail,
			KeyPath:          keyFlag,
			RPCURL:           rpcFlag,
			MaxCents:         maxCents,
			DryRun:           dryRun,
			ChannelID:        strings.TrimSpace(channelID),
			CumulativeAtomic: cumAtomic,
			Nonce:            nonce,
			KeepAuth:         keepAuth,
		})
	},
}

type payRequestOptions struct {
	TargetURL        string
	Method           string
	Body             string
	Headers          []string
	Rail             string
	KeyPath          string
	RPCURL           string
	MaxCents         int64
	DryRun           bool
	ChannelID        string
	CumulativeAtomic uint64
	Nonce            uint64
	KeepAuth         bool
}

func resolveUserToken(cmd *cobra.Command) (string, error) {
	token, _ := cmd.Flags().GetString("user-token")
	if strings.TrimSpace(token) == "" {
		token = os.Getenv("BLAZIUM_USER_TOKEN")
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", usageErrorf("a user access token is required: set BLAZIUM_USER_TOKEN or pass --user-token (create an account API key at https://blazium.games/settings/mcp or use an OAuth user access token; a deploy key cannot call this)")
	}
	return token, nil
}

func userServiceEndpoint(path string) (string, error) {
	rawBase := strings.TrimSpace(viper.GetString("url"))
	if err := checkServiceURL(rawBase); err != nil {
		return "", err
	}
	return strings.TrimRight(rawBase, "/") + path, nil
}

type parsed402Challenge struct {
	Protocol     string         `json:"protocol"`
	Method       string         `json:"method,omitempty"`
	Intent       string         `json:"intent,omitempty"`
	ID           string         `json:"id,omitempty"`
	Realm        string         `json:"realm,omitempty"`
	Expires      string         `json:"expires,omitempty"`
	Digest       string         `json:"digest,omitempty"`
	RawRequest   string         `json:"request,omitempty"`
	Network      string         `json:"network,omitempty"`
	Scheme       string         `json:"scheme,omitempty"`
	AmountAtomic uint64         `json:"amount_atomic"`
	AmountCents  int64          `json:"amount_cents"`
	Recipient    string         `json:"recipient,omitempty"`
	Mint         string         `json:"mint,omitempty"`
	FeePayer     string         `json:"fee_payer,omitempty"`
	RPCURL       string         `json:"rpc_url,omitempty"`
	Decimals     uint8          `json:"decimals"`
	Resource     map[string]any `json:"resource,omitempty"`
	RawOption    map[string]any `json:"raw_option,omitempty"`
}

func parse402Response(res *http.Response, body []byte, preferredRail string) ([]parsed402Challenge, error) {
	var out []parsed402Challenge

	// 1. Parse x402 V2 PAYMENT-REQUIRED header (or body accepts[])
	if hdr := strings.TrimSpace(res.Header.Get("PAYMENT-REQUIRED")); hdr != "" {
		if raw, err := base64.StdEncoding.DecodeString(hdr); err == nil {
			var doc struct {
				X402Version int              `json:"x402Version"`
				Resource    map[string]any   `json:"resource"`
				Accepts     []map[string]any `json:"accepts"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				for _, acc := range doc.Accepts {
					ch := parseX402AcceptOption(acc, doc.Resource)
					if ch.AmountAtomic > 0 {
						out = append(out, ch)
					}
				}
			}
		}
	}

	// 2. Parse MPP WWW-Authenticate: Payment ... headers
	for _, hdr := range res.Header.Values("WWW-Authenticate") {
		out = append(out, parseMPPAuthHeader(hdr)...)
	}

	// 3. Fallback: parse JSON body mpp_challenges / accepts if headers stripped by intermediate proxy.
	if len(out) == 0 && len(body) > 0 {
		var bodyDoc struct {
			Accepts       []map[string]any `json:"accepts"`
			Resource      map[string]any   `json:"resource"`
			MppChallenges []map[string]any `json:"mpp_challenges"`
			Challenges    []map[string]any `json:"challenges"`
		}
		if json.Unmarshal(body, &bodyDoc) == nil {
			for _, acc := range bodyDoc.Accepts {
				if ch := parseX402AcceptOption(acc, bodyDoc.Resource); ch.AmountAtomic > 0 {
					out = append(out, ch)
				}
			}
			for _, m := range append(bodyDoc.MppChallenges, bodyDoc.Challenges...) {
				if ch, ok := parseMPPMapChallenge(m); ok {
					out = append(out, ch)
				}
			}
		}
	}

	if len(out) == 0 {
		return nil, errors.New("HTTP 402 response carried no supported MPP or x402 V2 Solana payment challenge")
	}

	// Prioritize preferred protocol when specified.
	pref := strings.ToLower(strings.TrimSpace(preferredRail))
	if pref == "x402" || pref == "mpp" {
		filtered := make([]parsed402Challenge, 0, len(out))
		for _, c := range out {
			if c.Protocol == pref {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) > 0 {
			return filtered, nil
		}
	}
	return out, nil
}

func parseX402AcceptOption(acc, resource map[string]any) parsed402Challenge {
	ch := parsed402Challenge{
		Protocol:  "x402",
		Scheme:    fmt.Sprint(acc["scheme"]),
		Network:   fmt.Sprint(acc["network"]),
		Recipient: strings.TrimSpace(fmt.Sprint(acc["payTo"])),
		Mint:      strings.TrimSpace(fmt.Sprint(acc["asset"])),
		Decimals:  6,
		Resource:  resource,
		RawOption: acc,
	}
	if ch.Recipient == "<nil>" {
		ch.Recipient = ""
	}
	if ch.Mint == "<nil>" || ch.Mint == "" {
		ch.Mint = defaultSolanaUSDCMint
	}
	ch.AmountAtomic = parseAtomicAny(acc["amount"])
	if ch.AmountAtomic == 0 {
		ch.AmountAtomic = parseAtomicAny(acc["maxAmountRequired"])
	}
	ch.AmountCents = int64(ch.AmountAtomic / 10000)
	if extra, ok := acc["extra"].(map[string]any); ok {
		if fp, ok := extra["feePayer"].(string); ok {
			ch.FeePayer = strings.TrimSpace(fp)
		}
		if rpc, ok := extra["rpcUrl"].(string); ok {
			ch.RPCURL = strings.TrimSpace(rpc)
		}
	}
	return ch
}

func parseMPPAuthHeader(hdr string) []parsed402Challenge {
	var out []parsed402Challenge
	for _, seg := range splitPaymentChallenges(hdr) {
		params := parseKVAuthParams(seg)
		m := map[string]any{}
		for k, v := range params {
			m[k] = v
		}
		if ch, ok := parseMPPMapChallenge(m); ok {
			out = append(out, ch)
		}
	}
	return out
}

func splitPaymentChallenges(hdr string) []string {
	var parts []string
	rest := strings.TrimSpace(hdr)
	for len(rest) > 0 {
		idx := strings.Index(strings.ToLower(rest), "payment ")
		if idx < 0 {
			break
		}
		rest = rest[idx+len("payment "):]
		next := findNextPaymentPrefix(rest)
		if next < 0 {
			parts = append(parts, strings.TrimSpace(rest))
			break
		}
		parts = append(parts, strings.TrimSpace(strings.TrimRight(rest[:next], ", ")))
		rest = rest[next:]
	}
	return parts
}

func findNextPaymentPrefix(s string) int {
	inQuote := false
	esc := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if esc {
			esc = false
			continue
		}
		if c == '\\' {
			esc = true
			continue
		}
		if c == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && (c == ',' || c == ' ') {
			tail := strings.TrimLeft(s[i+1:], " ,")
			if strings.HasPrefix(strings.ToLower(tail), "payment ") {
				return i
			}
		}
	}
	return -1
}

func parseKVAuthParams(seg string) map[string]string {
	out := map[string]string{}
	i := 0
	for i < len(seg) {
		for i < len(seg) && (seg[i] == ' ' || seg[i] == ',' || seg[i] == '\t') {
			i++
		}
		eq := strings.IndexByte(seg[i:], '=')
		if eq < 0 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(seg[i : i+eq]))
		i += eq + 1
		var val string
		if i < len(seg) && seg[i] == '"' {
			i++
			var b strings.Builder
			for i < len(seg) {
				if seg[i] == '\\' && i+1 < len(seg) {
					b.WriteByte(seg[i+1])
					i += 2
					continue
				}
				if seg[i] == '"' {
					i++
					break
				}
				b.WriteByte(seg[i])
				i++
			}
			val = b.String()
		} else {
			start := i
			for i < len(seg) && seg[i] != ',' && seg[i] != ' ' {
				i++
			}
			val = strings.TrimSpace(seg[start:i])
		}
		if key != "" {
			out[key] = val
		}
	}
	return out
}

func parseMPPMapChallenge(m map[string]any) (parsed402Challenge, bool) {
	ch := parsed402Challenge{
		Protocol:   "mpp",
		ID:         strings.TrimSpace(fmt.Sprint(m["id"])),
		Realm:      strings.TrimSpace(fmt.Sprint(m["realm"])),
		Method:     strings.ToLower(strings.TrimSpace(fmt.Sprint(m["method"]))),
		Intent:     strings.ToLower(strings.TrimSpace(fmt.Sprint(m["intent"]))),
		RawRequest: strings.TrimSpace(fmt.Sprint(m["request"])),
		Expires:    strings.TrimSpace(fmt.Sprint(m["expires"])),
		Digest:     strings.TrimSpace(fmt.Sprint(m["digest"])),
		Decimals:   6,
	}
	if ch.ID == "<nil>" || ch.RawRequest == "<nil>" || ch.RawRequest == "" {
		return parsed402Challenge{}, false
	}
	if ch.Method != "solana" {
		return parsed402Challenge{}, false
	}
	raw, err := decodeFlexBase64(ch.RawRequest)
	if err != nil {
		return parsed402Challenge{}, false
	}
	var reqMap map[string]any
	if err := json.Unmarshal(raw, &reqMap); err != nil {
		return parsed402Challenge{}, false
	}
	ch.RawOption = reqMap
	ch.AmountAtomic = parseAtomicAny(reqMap["amount"])
	ch.AmountCents = int64(ch.AmountAtomic / 10000)
	ch.Recipient = strings.TrimSpace(fmt.Sprint(reqMap["recipient"]))
	if ch.Recipient == "<nil>" {
		ch.Recipient = ""
	}
	if mint, ok := reqMap["currency"].(string); ok && strings.TrimSpace(mint) != "" {
		ch.Mint = strings.TrimSpace(mint)
	} else {
		ch.Mint = defaultSolanaUSDCMint
	}
	if md, ok := reqMap["methodDetails"].(map[string]any); ok {
		if net, ok := md["network"].(string); ok {
			ch.Network = strings.TrimSpace(net)
		}
		if fp, ok := md["feePayer"].(string); ok {
			ch.FeePayer = strings.TrimSpace(fp)
		}
		if rpc, ok := md["rpcUrl"].(string); ok {
			ch.RPCURL = strings.TrimSpace(rpc)
		}
	}
	return ch, true
}

func decodeFlexBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64 payload")
}

func parseAtomicAny(v any) uint64 {
	switch t := v.(type) {
	case float64:
		if t > 0 {
			return uint64(t)
		}
	case int64:
		if t > 0 {
			return uint64(t)
		}
	case string:
		n, err := strconv.ParseUint(strings.TrimSpace(t), 10, 64)
		if err == nil {
			return n
		}
	}
	return 0
}

func executePayRequest(opts payRequestOptions) error {
	u, err := url.Parse(strings.TrimSpace(opts.TargetURL))
	if err != nil || u.Host == "" {
		return usageErrorf("invalid URL %q", redactURL(opts.TargetURL))
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopbackHost(u.Hostname())) {
		return usageErrorf("refusing insecure HTTP URL %s (must be https or loopback)", redactURL(opts.TargetURL))
	}

	reqMethod := strings.ToUpper(strings.TrimSpace(opts.Method))
	if reqMethod == "" {
		reqMethod = http.MethodGet
	}

	doRequest := func(extraHeader, extraValue string) (*http.Response, []byte, error) {
		var bodyReader io.Reader
		if opts.Body != "" {
			bodyReader = strings.NewReader(opts.Body)
		}
		req, err := http.NewRequest(reqMethod, opts.TargetURL, bodyReader)
		if err != nil {
			return nil, nil, err
		}
		for _, h := range opts.Headers {
			name, val, ok := strings.Cut(h, ":")
			if ok && strings.TrimSpace(name) != "" {
				req.Header.Set(strings.TrimSpace(name), strings.TrimSpace(val))
			}
		}
		if extraHeader != "" {
			req.Header.Set(extraHeader, extraValue)
		}
		res, err := patronHTTPClient().Do(req)
		if err != nil {
			return nil, nil, &networkError{err: err}
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
		return res, b, nil
	}

	res, body, err := doRequest("", "")
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusPaymentRequired {
		return printPayResult(res, body, nil)
	}

	challenges, err := parse402Response(res, body, opts.Rail)
	if err != nil {
		return err
	}
	chosen := pickBestChallenge(challenges, opts.Rail, opts.ChannelID != "")
	if opts.MaxCents > 0 && chosen.AmountCents > opts.MaxCents {
		return usageErrorf("payment quote %d cents exceeds --max-cents %d", chosen.AmountCents, opts.MaxCents)
	}

	if opts.DryRun {
		if jsonOutput {
			return emit(map[string]any{
				"ok":         true,
				"dry_run":    true,
				"status":     res.StatusCode,
				"selected":   chosen,
				"challenges": challenges,
			})
		}
		methodLabel := chosen.Method
		if methodLabel == "" {
			methodLabel = "solana"
		}
		intentLabel := chosen.Intent
		if intentLabel == "" {
			intentLabel = chosen.Scheme
		}
		logf("HTTP 402 payment quote (dry-run):\n  protocol: %s\n  method:   %s (%s)\n  amount:   %d cents (%d atomic)\n  payTo:    %s\n  network:  %s\n",
			chosen.Protocol, methodLabel, intentLabel, chosen.AmountCents, chosen.AmountAtomic, chosen.Recipient, chosen.Network)
		return nil
	}

	priv, _, err := solanaLoadKeypair(opts.KeyPath)
	if err != nil {
		return err
	}

	var authHdrName, authHdrVal string
	if opts.ChannelID != "" {
		cum := opts.CumulativeAtomic
		if cum == 0 {
			cum = chosen.AmountAtomic
		}
		nonce := opts.Nonce
		if nonce == 0 {
			nonce = 1
		}
		sig := solanaSignChannelVoucher(priv, opts.ChannelID, cum, nonce)
		payerB58 := solanaBase58Encode(priv.Public().(ed25519.PublicKey))
		if chosen.Protocol == "x402" {
			payload := map[string]any{
				"x402Version": 2,
				"resource":    chosen.Resource,
				"accepted":    chosen.RawOption,
				"payload": map[string]any{
					"channelId":        opts.ChannelID,
					"cumulativeAtomic": strconv.FormatUint(cum, 10),
					"nonce":            nonce,
					"signature":        sig,
					"payer":            payerB58,
				},
			}
			raw, _ := json.Marshal(payload)
			authHdrName = "PAYMENT-SIGNATURE"
			authHdrVal = base64.StdEncoding.EncodeToString(raw)
		} else {
			cred := map[string]any{
				"challenge": map[string]any{
					"id":      chosen.ID,
					"realm":   chosen.Realm,
					"method":  chosen.Method,
					"intent":  "session",
					"request": chosen.RawRequest,
					"expires": chosen.Expires,
					"digest":  chosen.Digest,
				},
				"payload": map[string]any{
					"channelId":        opts.ChannelID,
					"cumulativeAtomic": strconv.FormatUint(cum, 10),
					"nonce":            nonce,
					"signature":        sig,
					"payer":            payerB58,
				},
			}
			raw, _ := json.Marshal(cred)
			authHdrName = "Authorization"
			authHdrVal = "Payment " + base64.RawURLEncoding.EncodeToString(raw)
		}
	} else {
		rpcURL := opts.RPCURL
		if strings.TrimSpace(rpcURL) == "" {
			rpcURL = chosen.RPCURL
		}
		resolvedRPC, err := solanaRPCURL(rpcURL)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		blockhash, err := solanaGetLatestBlockhash(ctx, resolvedRPC)
		if err != nil {
			return err
		}
		txB64, err := solanaBuildSignedTransferTx(
			priv,
			chosen.FeePayer,
			chosen.Mint,
			chosen.Recipient,
			chosen.AmountAtomic,
			chosen.Decimals,
			blockhash,
			false,
		)
		if err != nil {
			return err
		}
		if chosen.Protocol == "x402" {
			payload := map[string]any{
				"x402Version": 2,
				"resource":    chosen.Resource,
				"accepted":    chosen.RawOption,
				"payload": map[string]any{
					"transaction": txB64,
				},
			}
			raw, _ := json.Marshal(payload)
			authHdrName = "PAYMENT-SIGNATURE"
			authHdrVal = base64.StdEncoding.EncodeToString(raw)
		} else {
			cred := map[string]any{
				"challenge": map[string]any{
					"id":      chosen.ID,
					"realm":   chosen.Realm,
					"method":  chosen.Method,
					"intent":  chosen.Intent,
					"request": chosen.RawRequest,
					"expires": chosen.Expires,
					"digest":  chosen.Digest,
				},
				"payload": map[string]any{
					"type":        "transaction",
					"transaction": txB64,
				},
			}
			raw, _ := json.Marshal(cred)
			authHdrName = "Authorization"
			authHdrVal = "Payment " + base64.RawURLEncoding.EncodeToString(raw)
		}
	}

	res2, body2, err := doRequest(authHdrName, authHdrVal)
	if err != nil {
		return err
	}
	if res2.StatusCode >= 300 {
		return fmt.Errorf("payment request returned HTTP %d: %s", res2.StatusCode, strings.TrimSpace(string(body2)))
	}
	return printPayResult(res2, body2, &chosen)
}

func pickBestChallenge(challenges []parsed402Challenge, rail string, preferSession bool) parsed402Challenge {
	pref := strings.ToLower(strings.TrimSpace(rail))
	for _, c := range challenges {
		if preferSession && (c.Intent == "session" || c.Scheme == "upto" || c.Scheme == "channel-voucher") {
			if pref == "" || pref == "auto" || c.Protocol == pref {
				return c
			}
		}
	}
	for _, c := range challenges {
		if pref == "" || pref == "auto" || c.Protocol == pref {
			return c
		}
	}
	return challenges[0]
}

func printPayResult(res *http.Response, body []byte, chosen *parsed402Challenge) error {
	var parsedReceipt any
	for _, h := range []string{"Payment-Receipt", "PAYMENT-RESPONSE"} {
		if v := strings.TrimSpace(res.Header.Get(h)); v != "" {
			if raw, err := decodeFlexBase64(v); err == nil {
				var m map[string]any
				if json.Unmarshal(raw, &m) == nil {
					parsedReceipt = m
					break
				}
			}
			parsedReceipt = v
			break
		}
	}
	var parsedBody any
	if json.Unmarshal(body, &parsedBody) != nil {
		parsedBody = string(body)
	}
	if jsonOutput {
		return emit(map[string]any{
			"ok":       res.StatusCode < 300,
			"status":   res.StatusCode,
			"receipt":  parsedReceipt,
			"protocol": chosen,
			"body":     parsedBody,
		})
	}
	if parsedReceipt != nil {
		rJSON, _ := json.Marshal(parsedReceipt)
		logf("Receipt: %s\n", string(rJSON))
	}
	fmt.Println(termText(strings.TrimSpace(string(body))))
	return nil
}

var channelsCmd = &cobra.Command{
	Use:   "channels",
	Short: "Open, fund, update, and close Solana Payment Channels (MPP session / x402 upto)",
}

var channelsListCmd = &cobra.Command{
	Use:     "list",
	Short:   "List payment channels for the signed-in account",
	Example: "  chauffeur channels list\n  chauffeur channels list --status open --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		st, _ := cmd.Flags().GetString("status")
		path := patronQuery("/private/channels", "status", strings.TrimSpace(st))
		return printUserAPI(cmd, http.MethodGet, path, nil)
	},
}

var channelsShowCmd = &cobra.Command{
	Use:     "show <channel-uid>",
	Short:   "Inspect a payment channel and its submitted vouchers",
	Example: "  chauffeur channels show ch_1234\n  chauffeur channels show ch_1234 --json",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return printUserAPI(cmd, http.MethodGet, patronResource("/private/channels", args[0]), nil)
	},
}

var channelsOpenCmd = &cobra.Command{
	Use:   "open",
	Short: "Register a Solana Payment Channel (with confirmed open transaction signature)",
	Example: "  chauffeur channels open --deposit-cents 500 --tx <sig>\n" +
		"  chauffeur channels open --deposit-cents 500 --scope sapi --game-uid <uid> --tx <sig>",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		depositCents, _ := cmd.Flags().GetInt64("deposit-cents")
		scope, _ := cmd.Flags().GetString("scope")
		gameUID, _ := cmd.Flags().GetString("game-uid")
		payee, _ := cmd.Flags().GetString("payee")
		txHash, _ := cmd.Flags().GetString("tx")
		keyFlag, _ := cmd.Flags().GetString("key")
		ttlHours, _ := cmd.Flags().GetInt64("ttl-hours")
		if depositCents < 1 {
			return usageErrorf("--deposit-cents must be at least 1")
		}
		priv, _, err := solanaLoadKeypair(keyFlag)
		if err != nil {
			return err
		}
		payerB58 := solanaBase58Encode(priv.Public().(ed25519.PublicKey))
		body := map[string]any{
			"scope":         strings.TrimSpace(scope),
			"payer_pubkey":  payerB58,
			"deposit_cents": depositCents,
			"ttl_hours":     ttlHours,
		}
		if strings.TrimSpace(gameUID) != "" {
			body["game_uid"] = strings.TrimSpace(gameUID)
		}
		if strings.TrimSpace(payee) != "" {
			body["payee_pubkey"] = strings.TrimSpace(payee)
		}
		if txHash = strings.TrimSpace(txHash); txHash != "" {
			body["open_tx_hash"] = txHash
			signature, err := signChannelOpen(cmd, priv, txHash)
			if err != nil {
				return err
			}
			body["payer_signature"] = signature
		}
		return printUserAPI(cmd, http.MethodPost, "/private/channels", body)
	},
}

// signChannelOpen signs that this wallet opens the channel for the signed-in
// account. The text is built here, so the service can't have another one signed.
func signChannelOpen(cmd *cobra.Command, priv ed25519.PrivateKey, txHash string) (string, error) {
	raw, err := callUserAPI(cmd, http.MethodGet, "/private/account", nil)
	if err != nil {
		return "", err
	}
	var account struct {
		Data struct {
			UID string `json:"uid"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &account) != nil || !validUID(account.Data.UID) {
		return "", fmt.Errorf("the service did not say which account is signed in, so the channel can't be signed")
	}
	logf("Signing with the payer wallet that it opens this channel for account %s\n", account.Data.UID)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte("blazium:channel-open:v1:"+account.Data.UID+":"+txHash))), nil
}

var channelsVoucherCmd = &cobra.Command{
	Use:   "voucher <channel-uid>",
	Short: "Sign and optionally submit a cumulative Solana Payment Channel voucher",
	Example: "  chauffeur channels voucher ch_1234 --cumulative-atomic 1000000 --nonce 2\n" +
		"  chauffeur channels voucher ch_1234 --cumulative-atomic 1000000 --nonce 2 --submit=false --json",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		uid := strings.TrimSpace(args[0])
		cumAtomic, _ := cmd.Flags().GetUint64("cumulative-atomic")
		nonce, _ := cmd.Flags().GetUint64("nonce")
		resource, _ := cmd.Flags().GetString("resource")
		keyFlag, _ := cmd.Flags().GetString("key")
		submit, _ := cmd.Flags().GetBool("submit")
		if cumAtomic == 0 {
			return usageErrorf("--cumulative-atomic must be positive")
		}
		priv, _, err := solanaLoadKeypair(keyFlag)
		if err != nil {
			return err
		}
		sig := solanaSignChannelVoucher(priv, uid, cumAtomic, nonce)
		if !submit {
			if jsonOutput {
				return emit(map[string]any{
					"ok":                true,
					"channel_uid":       uid,
					"cumulative_atomic": cumAtomic,
					"nonce":             nonce,
					"signature":         sig,
					"payer_pubkey":      solanaBase58Encode(priv.Public().(ed25519.PublicKey)),
				})
			}
			fmt.Println(termSafe(sig))
			return nil
		}
		body := map[string]any{
			"cumulative_atomic": cumAtomic,
			"nonce":             nonce,
			"signature":         sig,
			"resource":          strings.TrimSpace(resource),
		}
		return printUserAPI(cmd, http.MethodPost, patronResource("/private/channels", uid)+"/voucher", body)
	},
}

var channelsCloseCmd = &cobra.Command{
	Use:     "close <channel-uid>",
	Short:   "Close and settle a payment channel and trigger any unspent USDC refund",
	Example: "  chauffeur channels close ch_1234\n  chauffeur channels close ch_1234 --json",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return printUserAPI(cmd, http.MethodPost, patronResource("/private/channels", args[0])+"/close", map[string]any{})
	},
}
