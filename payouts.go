package main

import (
	"crypto/ed25519"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func init() {
	payoutsCmd.PersistentFlags().String("user-token", "", "Account access token (overrides BLAZIUM_USER_TOKEN). This is not a deploy key.")

	payoutsSetPayPalCmd.Flags().String("email", "", "PayPal account email")
	payoutsSetPayPalCmd.Flags().Bool("enabled", true, "Enable PayPal payouts")

	payoutsSetSolanaCmd.Flags().String("address", "", "Solana wallet public address (defaults to --key)")
	payoutsSetSolanaCmd.Flags().String("key", "", "Local Solana keypair path to read address from")
	payoutsSetSolanaCmd.Flags().Bool("enabled", true, "Enable direct Solana USDC payouts (45 business days SLA)")

	payoutsSetStripeCryptoCmd.Flags().String("chain", "solana", "Supported chain: solana, base, tempo, ethereum, polygon, arbitrum, optimism, avalanche, or stellar")
	payoutsSetStripeCryptoCmd.Flags().String("address", "", "Destination wallet address on the chosen chain")
	payoutsSetStripeCryptoCmd.Flags().Bool("enabled", true, "Enable Stripe Crypto payouts (45 business days SLA)")

	payoutsSetCryptoCmd.Flags().String("address", "", "Destination USDC wallet address")
	payoutsSetCryptoCmd.Flags().Bool("enabled", true, "Enable legacy USDC payouts (45 business days SLA)")

	payoutsCashOutCmd.Flags().Int64("amount-cents", 0, "Amount to cash out in cents (minimum 2500 = $25.00)")
	payoutsCashOutCmd.Flags().String("method", "", "Payout rail: stripe, stripe_crypto, solana, paypal, or crypto")
	payoutsCashOutCmd.Flags().String("idempotency-key", "", "Unique idempotency key (auto-generated if omitted)")
	_ = payoutsCashOutCmd.MarkFlagRequired("amount-cents")

	payoutsCmd.AddCommand(
		payoutsShowCmd,
		payoutsSetPayPalCmd,
		payoutsSetSolanaCmd,
		payoutsSetStripeCryptoCmd,
		payoutsSetCryptoCmd,
		payoutsStripeCryptoOnboardCmd,
		payoutsCashOutCmd,
	)
	rootCmd.AddCommand(payoutsCmd)
}

var payoutsCmd = &cobra.Command{
	Use:   "payouts",
	Short: "Configure developer payout rails (Stripe, Stripe Crypto, Solana, PayPal) and cash out",
}

var payoutsShowCmd = &cobra.Command{
	Use:     "show",
	Short:   "Show configured payout rails, readiness, and 45-business-day crypto notices",
	Example: "  chauffeur payouts show\n  chauffeur payouts show --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return printUserAPI(cmd, http.MethodGet, "/private/wallet/payouts", nil)
	},
}

var payoutsSetPayPalCmd = &cobra.Command{
	Use:     "set-paypal",
	Short:   "Configure PayPal as a payout rail",
	Example: "  chauffeur payouts set-paypal --email dev@example.com --enabled=true",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		email, _ := cmd.Flags().GetString("email")
		enabled, _ := cmd.Flags().GetBool("enabled")
		return printUserAPI(cmd, http.MethodPut, "/private/wallet/payouts/paypal", map[string]any{
			"enabled": enabled,
			"email":   strings.TrimSpace(email),
		})
	},
}

var payoutsSetSolanaCmd = &cobra.Command{
	Use:   "set-solana",
	Short: "Configure direct Solana USDC payouts (45-business-day settlement SLA)",
	Example: "  chauffeur payouts set-solana --address <solana-pubkey> --enabled=true\n" +
		"  chauffeur payouts set-solana --key ~/.blazium/solana.json --enabled=true",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		addr, _ := cmd.Flags().GetString("address")
		keyFlag, _ := cmd.Flags().GetString("key")
		enabled, _ := cmd.Flags().GetBool("enabled")
		addr = strings.TrimSpace(addr)
		if addr == "" && strings.TrimSpace(keyFlag) != "" {
			priv, _, err := solanaLoadKeypair(keyFlag)
			if err != nil {
				return err
			}
			addr = solanaBase58Encode(priv.Public().(ed25519.PublicKey))
		}
		if enabled && addr == "" {
			priv, _, err := solanaLoadKeypair("")
			if err == nil {
				addr = solanaBase58Encode(priv.Public().(ed25519.PublicKey))
			}
		}
		return printUserAPI(cmd, http.MethodPut, "/private/wallet/payouts/solana", map[string]any{
			"enabled": enabled,
			"address": addr,
		})
	},
}

var payoutsSetStripeCryptoCmd = &cobra.Command{
	Use:   "set-stripe-crypto",
	Short: "Configure Stripe Crypto USDC payouts (45-business-day settlement SLA)",
	Example: "  chauffeur payouts set-stripe-crypto --chain solana --address <pubkey> --enabled=true\n" +
		"  chauffeur payouts set-stripe-crypto --chain base --address 0x1111111111111111111111111111111111111111",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		chain, _ := cmd.Flags().GetString("chain")
		addr, _ := cmd.Flags().GetString("address")
		enabled, _ := cmd.Flags().GetBool("enabled")
		return printUserAPI(cmd, http.MethodPut, "/private/wallet/payouts/stripe-crypto", map[string]any{
			"enabled": enabled,
			"chain":   strings.ToLower(strings.TrimSpace(chain)),
			"address": strings.TrimSpace(addr),
		})
	},
}

var payoutsSetCryptoCmd = &cobra.Command{
	Use:     "set-crypto",
	Short:   "Configure legacy crypto payout address (45-business-day settlement SLA)",
	Example: "  chauffeur payouts set-crypto --address <wallet-address> --enabled=true",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		addr, _ := cmd.Flags().GetString("address")
		enabled, _ := cmd.Flags().GetBool("enabled")
		return printUserAPI(cmd, http.MethodPut, "/private/wallet/payouts/crypto", map[string]any{
			"enabled": enabled,
			"address": strings.TrimSpace(addr),
		})
	},
}

var payoutsStripeCryptoOnboardCmd = &cobra.Command{
	Use:     "stripe-crypto-onboard",
	Short:   "Start Stripe Crypto payout onboarding and verification",
	Example: "  chauffeur payouts stripe-crypto-onboard --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return printUserAPI(cmd, http.MethodPost, "/private/wallet/payouts/stripe-crypto/onboard", map[string]any{})
	},
}

var payoutsCashOutCmd = &cobra.Command{
	Use:   "cash-out",
	Short: "Request a cash-out on Stripe, Stripe Crypto, Solana, PayPal, or crypto",
	Example: "  chauffeur payouts cash-out --amount-cents 2500 --method solana\n" +
		"  chauffeur payouts cash-out --amount-cents 5000 --method stripe_crypto --idempotency-key payout-001",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		amountCents, _ := cmd.Flags().GetInt64("amount-cents")
		method, _ := cmd.Flags().GetString("method")
		idem, _ := cmd.Flags().GetString("idempotency-key")
		if amountCents < 2500 {
			return usageErrorf("--amount-cents must be at least 2500 ($25.00)")
		}
		method = strings.ToLower(strings.TrimSpace(method))
		switch method {
		case "", "stripe", "stripe_crypto", "solana", "paypal", "crypto":
		default:
			return usageErrorf("--method must be stripe, stripe_crypto, solana, paypal, or crypto")
		}
		if strings.TrimSpace(idem) == "" {
			idem = fmt.Sprintf("cli-%d", time.Now().UTC().UnixNano())
		}
		return printUserAPI(cmd, http.MethodPost, "/private/wallet/cash-out", map[string]any{
			"amount_cents":    amountCents,
			"method":          method,
			"idempotency_key": strings.TrimSpace(idem),
		})
	},
}
