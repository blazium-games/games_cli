package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

func init() {
	walletCmd.PersistentFlags().String("user-token", "", "Account access token (overrides BLAZIUM_USER_TOKEN). This is not a deploy key.")
	walletTxCmd.Flags().Int("limit", 25, "Maximum transactions to return")
	walletTxCmd.Flags().Int("offset", 0, "Offset into transaction history")

	walletTopUpCmd.Flags().Int64("amount-cents", 0, "Top-up amount in cents (at least 500 = $5.00)")
	walletTopUpCmd.Flags().String("method", "mpp", "Payment rail: mpp, x402, or card")
	walletTopUpCmd.Flags().String("key", "", "Path to local Solana keypair JSON (defaults to ~/.blazium/solana.json)")
	walletTopUpCmd.Flags().String("rpc", "", "Solana JSON-RPC URL")
	walletTopUpCmd.Flags().Bool("pay", false, "Sign and submit payment immediately when HTTP 402 is returned")
	walletTopUpCmd.Flags().Int64("max-cents", 0, "Refuse paying more than this many cents (0 disables cap)")
	walletTopUpCmd.Flags().Bool("dry-run", false, "Fetch and display the HTTP 402 payment quote without signing or submitting")
	_ = walletTopUpCmd.MarkFlagRequired("amount-cents")

	walletCmd.AddCommand(walletShowCmd, walletOptionsCmd, walletTxCmd, walletTopUpCmd)
	rootCmd.AddCommand(walletCmd)
}

var walletCmd = &cobra.Command{
	Use:   "wallet",
	Short: "Inspect wallet balance, transaction history, and top-up options",
}

var walletShowCmd = &cobra.Command{
	Use:     "show",
	Short:   "Show the signed-in account's wallet balance and limits",
	Example: "  chauffeur wallet show\n  chauffeur wallet show --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return printUserAPI(cmd, http.MethodGet, "/private/wallet", nil)
	},
}

var walletOptionsCmd = &cobra.Command{
	Use:     "options",
	Short:   "Show available wallet top-up and checkout payment rails",
	Example: "  chauffeur wallet options\n  chauffeur wallet options --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return printUserAPI(cmd, http.MethodGet, "/private/wallet/payment-options", nil)
	},
}

var walletTxCmd = &cobra.Command{
	Use:     "transactions",
	Short:   "List wallet balance ledger transactions",
	Example: "  chauffeur wallet transactions\n  chauffeur wallet transactions --limit 10 --offset 0 --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		limit, _ := cmd.Flags().GetInt("limit")
		offset, _ := cmd.Flags().GetInt("offset")
		path := fmt.Sprintf("/private/wallet/transactions?limit=%d&offset=%d", limit, offset)
		return printUserAPI(cmd, http.MethodGet, path, nil)
	},
}

var walletTopUpCmd = &cobra.Command{
	Use:   "top-up",
	Short: "Create or settle a wallet top-up via card, MPP, or x402 V2",
	Example: "  chauffeur wallet top-up --amount-cents 1000 --method mpp --dry-run\n" +
		"  chauffeur wallet top-up --amount-cents 1000 --method mpp --pay --json\n" +
		"  chauffeur wallet top-up --amount-cents 1000 --method card",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		amountCents, _ := cmd.Flags().GetInt64("amount-cents")
		method, _ := cmd.Flags().GetString("method")
		method = strings.ToLower(strings.TrimSpace(method))
		if amountCents < 500 {
			return usageErrorf("--amount-cents must be at least 500 ($5.00)")
		}
		if method == "card" || method == "stripe" {
			return printUserAPI(cmd, http.MethodPost, "/private/wallet/top-up", map[string]any{
				"amount_cents": amountCents,
			})
		}
		if method != "mpp" && method != "x402" {
			return usageErrorf("--method must be mpp, x402, or card")
		}
		payFlag, _ := cmd.Flags().GetBool("pay")
		dryRun, _ := cmd.Flags().GetBool("dry-run")
		if !payFlag && !dryRun {
			dryRun = true
		}
		keyFlag, _ := cmd.Flags().GetString("key")
		rpcFlag, _ := cmd.Flags().GetString("rpc")
		maxCents, _ := cmd.Flags().GetInt64("max-cents")
		if maxCents > 0 && amountCents > maxCents {
			return usageErrorf("top-up amount %d cents exceeds --max-cents %d", amountCents, maxCents)
		}
		target, err := userServiceEndpoint("/private/wallet/top-up/mpp")
		if err != nil {
			return err
		}
		tok, err := resolveUserToken(cmd)
		if err != nil {
			return err
		}
		payload := `{"amount_cents":` + strconv.FormatInt(amountCents, 10) + `}`
		return executePayRequest(payRequestOptions{
			TargetURL: target,
			Method:    http.MethodPost,
			Body:      payload,
			Headers:   []string{"Content-Type: application/json", "Authorization: Bearer " + tok},
			Rail:      method,
			KeyPath:   keyFlag,
			RPCURL:    rpcFlag,
			MaxCents:  maxCents,
			DryRun:    dryRun,
			KeepAuth:  true,
		})
	},
}
