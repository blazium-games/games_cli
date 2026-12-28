package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempSolanaKey(t *testing.T) (string, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ints := make([]int, len(priv))
	for i, b := range priv {
		ints[i] = int(b)
	}
	raw, _ := json.Marshal(ints)
	p := filepath.Join(t.TempDir(), "solana.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, priv, solanaBase58Encode(pub)
}

func TestSolanaBase58ATACurveAndVoucherSigning(t *testing.T) {
	_, priv, pubB58 := writeTempSolanaKey(t)
	pk, err := solanaParsePubkey(pubB58)
	if err != nil || solanaBase58Encode(pk[:]) != pubB58 {
		t.Fatalf("base58 roundtrip failed: err=%v got=%q want=%q", err, solanaBase58Encode(pk[:]), pubB58)
	}

	mintPK, err := solanaParsePubkey(defaultSolanaUSDCMint)
	if err != nil {
		t.Fatal(err)
	}
	tokPK, _ := solanaParsePubkey(splTokenProgramAddr)
	ata, err := solanaDeriveATA(pk, mintPK, tokPK)
	if err != nil {
		t.Fatal(err)
	}
	if solanaIsOnEd25519Curve(ata) {
		t.Fatalf("ATA %s must sit off the ed25519 curve", solanaBase58Encode(ata[:]))
	}

	sigB64 := solanaSignChannelVoucher(priv, "ch_test_123", 1250000, 7)
	sigBytes, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		t.Fatalf("invalid voucher sig: len=%d err=%v", len(sigBytes), err)
	}
	var msg [50]byte
	chHash := sha256.Sum256([]byte("blazium:channel:v1:ch_test_123"))
	copy(msg[:32], chHash[:])
	binary.LittleEndian.PutUint64(msg[32:40], 1250000)
	binary.LittleEndian.PutUint64(msg[40:48], 7)
	binary.LittleEndian.PutUint16(msg[48:50], solanaVoucherVersion)
	if !ed25519.Verify(priv.Public().(ed25519.PublicKey), msg[:], sigBytes) {
		t.Fatal("50-byte channel voucher signature failed Ed25519 verification")
	}
}

func TestSolanaBuildSignedTransferTxSingleAndSponsored(t *testing.T) {
	_, priv, _ := writeTempSolanaKey(t)
	_, feePriv, feePubB58 := writeTempSolanaKey(t)
	_, recipPriv, recipB58 := writeTempSolanaKey(t)
	_ = feePriv
	_ = recipPriv

	var bh [32]byte
	bh[0] = 9
	bh[31] = 42

	txSingle, err := solanaBuildSignedTransferTx(priv, "", defaultSolanaUSDCMint, recipB58, 5_000_000, 6, bh, false)
	if err != nil {
		t.Fatal(err)
	}
	rawSingle, err := base64.StdEncoding.DecodeString(txSingle)
	if err != nil {
		t.Fatal(err)
	}
	if rawSingle[0] != 1 {
		t.Fatalf("single-signer tx sig count = %d, want 1", rawSingle[0])
	}
	msgSingle := rawSingle[1+64:]
	if !ed25519.Verify(priv.Public().(ed25519.PublicKey), msgSingle, rawSingle[1:65]) {
		t.Fatal("single-signer transaction signature failed Ed25519 verify")
	}

	txSponsored, err := solanaBuildSignedTransferTx(priv, feePubB58, defaultSolanaUSDCMint, recipB58, 5_000_000, 6, bh, true)
	if err != nil {
		t.Fatal(err)
	}
	rawSpon, err := base64.StdEncoding.DecodeString(txSponsored)
	if err != nil {
		t.Fatal(err)
	}
	if rawSpon[0] != 2 {
		t.Fatalf("sponsored tx sig count = %d, want 2", rawSpon[0])
	}
	msgSpon := rawSpon[1+128:]
	if !ed25519.Verify(priv.Public().(ed25519.PublicKey), msgSpon, rawSpon[1+64:1+128]) {
		t.Fatal("sponsored client signature in slot 1 failed Ed25519 verify")
	}
}

func TestExecutePayRequestMPPAndX402AndGuardrails(t *testing.T) {
	keyPath, _, _ := writeTempSolanaKey(t)
	_, recipPriv, recipB58 := writeTempSolanaKey(t)
	_, feePriv, feePubB58 := writeTempSolanaKey(t)
	_ = recipPriv
	_ = feePriv

	bhBytes := make([]byte, 32)
	bhBytes[0] = 7
	bhB58 := solanaBase58Encode(bhBytes)

	rpcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"value": map[string]any{"blockhash": bhB58},
			},
		})
	}))
	defer rpcSrv.Close()

	reqJSON, _ := json.Marshal(map[string]any{
		"amount":    "5000000",
		"currency":  defaultSolanaUSDCMint,
		"recipient": recipB58,
		"methodDetails": map[string]any{
			"network":  "solana:5eykt4UsFv8P8NJdTREpY1vzqKqZKvdp",
			"feePayer": feePubB58,
		},
	})
	reqB64 := base64.RawURLEncoding.EncodeToString(reqJSON)
	x402Doc, _ := json.Marshal(map[string]any{
		"x402Version": 2,
		"resource":    map[string]any{"url": "https://api.blazium.online/paid"},
		"accepts": []map[string]any{{
			"scheme":  "exact",
			"network": "solana:5eykt4UsFv8P8NJdTREpY1vzqKqZKvdp",
			"amount":  "5000000",
			"payTo":   recipB58,
			"asset":   defaultSolanaUSDCMint,
			"extra":   map[string]any{"feePayer": feePubB58},
		}},
	})

	calls := 0
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Payment ") {
			raw, err := decodeFlexBase64(strings.TrimPrefix(auth, "Payment "))
			if err != nil {
				http.Error(w, "bad payment cred", http.StatusBadRequest)
				return
			}
			var cred map[string]any
			_ = json.Unmarshal(raw, &cred)
			pl, _ := cred["payload"].(map[string]any)
			if strings.TrimSpace(pl["transaction"].(string)) == "" {
				http.Error(w, "missing tx", http.StatusBadRequest)
				return
			}
			rec, _ := json.Marshal(map[string]any{"status": "settled", "method": "solana", "tx": "sig_mpp_1"})
			w.Header().Set("Payment-Receipt", base64.RawURLEncoding.EncodeToString(rec))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paid":"mpp"}`))
			return
		}
		if sig := r.Header.Get("PAYMENT-SIGNATURE"); sig != "" {
			rec, _ := json.Marshal(map[string]any{"success": true, "transaction": "sig_x402_1"})
			w.Header().Set("PAYMENT-RESPONSE", base64.StdEncoding.EncodeToString(rec))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paid":"x402"}`))
			return
		}
		w.Header().Add("WWW-Authenticate", `Payment id="ch_1", realm="blazium.games", method="solana", intent="charge", request="`+reqB64+`", expires="2099-01-01T00:00:00Z", digest="abc"`)
		w.Header().Set("PAYMENT-REQUIRED", base64.StdEncoding.EncodeToString(x402Doc))
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"code":4020,"message":"payment required"}}`))
	}))
	defer apiSrv.Close()

	// 1. Guardrail blocks > max-cents without hitting second request
	calls = 0
	if err := executePayRequest(payRequestOptions{
		TargetURL: apiSrv.URL + "/paid",
		Rail:      "mpp",
		KeyPath:   keyPath,
		RPCURL:    rpcSrv.URL,
		MaxCents:  100,
	}); err == nil || calls != 1 {
		t.Fatalf("expected --max-cents failure on single call: err=%v calls=%d", err, calls)
	}

	// 2. Dry-run stops cleanly after 1 call
	calls = 0
	if err := executePayRequest(payRequestOptions{
		TargetURL: apiSrv.URL + "/paid",
		Rail:      "x402",
		DryRun:    true,
	}); err != nil || calls != 1 {
		t.Fatalf("dry-run failed: err=%v calls=%d", err, calls)
	}

	// 3. Full MPP payment roundtrip
	calls = 0
	if err := executePayRequest(payRequestOptions{
		TargetURL: apiSrv.URL + "/paid",
		Rail:      "mpp",
		KeyPath:   keyPath,
		RPCURL:    rpcSrv.URL,
		MaxCents:  500,
	}); err != nil || calls != 2 {
		t.Fatalf("mpp roundtrip failed: err=%v calls=%d", err, calls)
	}

	// 4. Full x402 V2 payment roundtrip
	calls = 0
	if err := executePayRequest(payRequestOptions{
		TargetURL: apiSrv.URL + "/paid",
		Rail:      "x402",
		KeyPath:   keyPath,
		RPCURL:    rpcSrv.URL,
		MaxCents:  500,
	}); err != nil || calls != 2 {
		t.Fatalf("x402 roundtrip failed: err=%v calls=%d", err, calls)
	}

	// 5. Payment Channel voucher mode (no Solana RPC needed)
	calls = 0
	oldOut := stdout
	stdout = os.Stdout
	defer func() { stdout = oldOut }()
	if err := executePayRequest(payRequestOptions{
		TargetURL: apiSrv.URL + "/paid",
		Rail:      "x402",
		KeyPath:   keyPath,
		ChannelID: "ch_test_voucher",
		Nonce:     3,
	}); err != nil || calls != 2 {
		t.Fatalf("channel voucher pay roundtrip failed: err=%v calls=%d", err, calls)
	}
}

func TestWalletPayoutsAndChannelsCommandsSendExpectedPayloads(t *testing.T) {
	keyPath, priv, _ := writeTempSolanaKey(t)
	var seen []string
	var opened map[string]any
	accountUID := "0b6f2d1e-4c55-4c0a-9a41-0f6f3a3c9d11"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/api/v1/private/channels" {
			opened = body
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"ok": true, "body": body, "uid": accountUID}})
	}))
	defer srv.Close()

	t.Setenv("BLAZIUM_USER_TOKEN", "test_user_tok")
	t.Setenv("BLAZIUM_SOLANA_KEYPAIR", keyPath)

	apiBase := srv.URL + "/api/v1"
	t.Cleanup(func() { rootCmd.SetArgs(nil) })

	// Re-point viper URL temporarily for printUserAPI.
	rootCmd.SetArgs([]string{"--url", apiBase, "payouts", "set-solana", "--enabled=true"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("set-solana failed: %v", err)
	}
	rootCmd.SetArgs([]string{"--url", apiBase, "payouts", "set-stripe-crypto", "--chain", "base", "--address", "0x1111111111111111111111111111111111111111"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("set-stripe-crypto failed: %v", err)
	}
	rootCmd.SetArgs([]string{"--url", apiBase, "payouts", "cash-out", "--amount-cents", "2500", "--method", "solana", "--idempotency-key", "k1"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("cash-out failed: %v", err)
	}
	rootCmd.SetArgs([]string{"--url", apiBase, "channels", "open", "--deposit-cents", "500", "--tx", "5txsig11111111111111111111111111111111111111111111111111111111"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("channels open failed: %v", err)
	}
	rootCmd.SetArgs([]string{"--url", apiBase, "channels", "voucher", "ch_123", "--cumulative-atomic", "1000000", "--nonce", "2"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("channels voucher failed: %v", err)
	}
	rootCmd.SetArgs([]string{"--url", apiBase, "channels", "close", "ch_123"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("channels close failed: %v", err)
	}
	text := "blazium:channel-open:v1:" + accountUID + ":5txsig11111111111111111111111111111111111111111111111111111111"
	signature, _ := opened["payer_signature"].(string)
	raw, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || !ed25519.Verify(priv.Public().(ed25519.PublicKey), []byte(text), raw) {
		t.Fatalf("payer_signature %q does not sign %q", signature, text)
	}
	want := []string{
		"PUT /api/v1/private/wallet/payouts/solana",
		"PUT /api/v1/private/wallet/payouts/stripe-crypto",
		"POST /api/v1/private/wallet/cash-out",
		"GET /api/v1/private/account",
		"POST /api/v1/private/channels",
		"POST /api/v1/private/channels/ch_123/voucher",
		"POST /api/v1/private/channels/ch_123/close",
	}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("requests = %v, want %v", seen, want)
	}

	// Nothing is signed for an answer that is not an account number.
	seen, accountUID = nil, "somebody:else"
	rootCmd.SetArgs([]string{"--url", apiBase, "channels", "open", "--deposit-cents", "500", "--tx", "5txsig"})
	if err := rootCmd.Execute(); err == nil || len(seen) != 1 {
		t.Fatalf("err = %v after %v", err, seen)
	}
}
