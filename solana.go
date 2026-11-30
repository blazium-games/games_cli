package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	defaultSolanaMainnetRPC = "https://api.mainnet-beta.solana.com"
	defaultSolanaUSDCMint   = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	splTokenProgramAddr     = "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
	splATAProgramAddr       = "ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL"
	solanaSystemProgramAddr = "11111111111111111111111111111111"
	solanaAtomicPerUSDC     = 1_000_000
	solanaVoucherVersion    = uint16(1)
)

const solanaBase58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

var (
	solanaB58Map [256]int8
	ed25519P     *big.Int
	ed25519D     *big.Int
)

func init() {
	for i := range solanaB58Map {
		solanaB58Map[i] = -1
	}
	for i, c := range solanaBase58Alphabet {
		solanaB58Map[c] = int8(i)
	}
	ed25519P, _ = new(big.Int).SetString("57896044618658097711785492504343953926634992332820282019728792003956564819949", 10)
	num := big.NewInt(-121665)
	den := big.NewInt(121666)
	invDen := new(big.Int).ModInverse(den, ed25519P)
	ed25519D = new(big.Int).Mod(new(big.Int).Mul(num, invDen), ed25519P)
	if ed25519D.Sign() < 0 {
		ed25519D.Add(ed25519D, ed25519P)
	}

	solanaKeygenCmd.Flags().String("out", "", "Output path for keypair JSON (default: ~/.blazium/solana.json)")
	solanaKeygenCmd.Flags().Bool("force", false, "Overwrite an existing keypair file")
	solanaPubkeyCmd.Flags().String("key", "", "Path to keypair JSON or BLAZIUM_SOLANA_KEYPAIR override")
	solanaBalanceCmd.Flags().String("address", "", "Solana public address (defaults to --key)")
	solanaBalanceCmd.Flags().String("key", "", "Path to keypair JSON or BLAZIUM_SOLANA_KEYPAIR override")
	solanaBalanceCmd.Flags().String("rpc", "", "Solana JSON-RPC URL (default: BLAZIUM_SOLANA_RPC_URL or mainnet-beta)")
	solanaBalanceCmd.Flags().String("mint", defaultSolanaUSDCMint, "SPL USDC mint address")

	solanaCmd.AddCommand(solanaKeygenCmd, solanaPubkeyCmd, solanaBalanceCmd)
	rootCmd.AddCommand(solanaCmd)
}

var solanaCmd = &cobra.Command{
	Use:   "solana",
	Short: "Create local Solana Ed25519 keys and check SOL/USDC balances",
}

var solanaKeygenCmd = &cobra.Command{
	Use:   "keygen",
	Short: "Generate a local Ed25519 Solana keypair JSON file",
	Example: "  chauffeur solana keygen\n" +
		"  chauffeur solana keygen --out ~/.blazium/solana.json --force --json",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		outPath, _ := cmd.Flags().GetString("out")
		force, _ := cmd.Flags().GetBool("force")
		if strings.TrimSpace(outPath) == "" {
			p, err := solanaDefaultKeyPath()
			if err != nil {
				return err
			}
			outPath = p
		}
		if !force {
			if _, err := os.Stat(outPath); err == nil {
				return usageErrorf("keypair already exists at %s; pass --force to overwrite", outPath)
			}
		}
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
			return err
		}
		ints := make([]int, len(priv))
		for i, b := range priv {
			ints[i] = int(b)
		}
		raw, err := json.Marshal(ints)
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		if err := os.WriteFile(outPath, raw, 0o600); err != nil {
			return err
		}
		pubkeyB58 := solanaBase58Encode(pub)
		if jsonOutput {
			return emit(map[string]any{
				"ok":      true,
				"pubkey":  pubkeyB58,
				"path":    outPath,
				"created": true,
			})
		}
		logf("Generated Solana keypair %s\nSaved to %s\n", pubkeyB58, outPath)
		return nil
	},
}

var solanaPubkeyCmd = &cobra.Command{
	Use:     "pubkey",
	Short:   "Print the Solana public address for the configured keypair",
	Example: "  chauffeur solana pubkey\n  chauffeur solana pubkey --key ~/.blazium/solana.json --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		keyFlag, _ := cmd.Flags().GetString("key")
		priv, src, err := solanaLoadKeypair(keyFlag)
		if err != nil {
			return err
		}
		pubkeyB58 := solanaBase58Encode(priv.Public().(ed25519.PublicKey))
		if jsonOutput {
			return emit(map[string]any{
				"ok":     true,
				"pubkey": pubkeyB58,
				"path":   src,
			})
		}
		fmt.Println(termSafe(pubkeyB58))
		return nil
	},
}

var solanaBalanceCmd = &cobra.Command{
	Use:     "balance",
	Short:   "Check native SOL and SPL USDC balances on Solana RPC",
	Example: "  chauffeur solana balance\n  chauffeur solana balance --address <pubkey> --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		addr, _ := cmd.Flags().GetString("address")
		keyFlag, _ := cmd.Flags().GetString("key")
		rpcFlag, _ := cmd.Flags().GetString("rpc")
		mintB58, _ := cmd.Flags().GetString("mint")

		addr = strings.TrimSpace(addr)
		if addr == "" {
			priv, _, err := solanaLoadKeypair(keyFlag)
			if err != nil {
				return err
			}
			addr = solanaBase58Encode(priv.Public().(ed25519.PublicKey))
		}
		ownerPK, err := solanaParsePubkey(addr)
		if err != nil {
			return usageErrorf("invalid Solana address: %v", err)
		}
		mintPK, err := solanaParsePubkey(mintB58)
		if err != nil {
			return usageErrorf("invalid mint address: %v", err)
		}
		rpcURL, err := solanaRPCURL(rpcFlag)
		if err != nil {
			return err
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		var balRes struct {
			Value uint64 `json:"value"`
		}
		if err := solanaRPC(ctx, rpcURL, "getBalance", []any{addr, map[string]any{"commitment": "confirmed"}}, &balRes); err != nil {
			return err
		}

		tokProg, _ := solanaParsePubkey(splTokenProgramAddr)
		ataPK, err := solanaDeriveATA(ownerPK, mintPK, tokProg)
		if err != nil {
			return err
		}
		ataB58 := solanaBase58Encode(ataPK[:])

		usdcRaw := uint64(0)
		var tokRes struct {
			Value struct {
				Amount string `json:"amount"`
			} `json:"value"`
		}
		if err := solanaRPC(ctx, rpcURL, "getTokenAccountBalance", []any{ataB58, map[string]any{"commitment": "confirmed"}}, &tokRes); err == nil {
			if n, pErr := strconv.ParseUint(strings.TrimSpace(tokRes.Value.Amount), 10, 64); pErr == nil {
				usdcRaw = n
			}
		}

		solStr := fmt.Sprintf("%.9f", float64(balRes.Value)/1e9)
		usdcStr := fmt.Sprintf("%.6f", float64(usdcRaw)/solanaAtomicPerUSDC)
		if jsonOutput {
			return emit(map[string]any{
				"ok":       true,
				"address":  addr,
				"ata":      ataB58,
				"mint":     mintB58,
				"rpc":      redactURL(rpcURL),
				"lamports": balRes.Value,
				"sol":      solStr,
				"usdc_raw": strconv.FormatUint(usdcRaw, 10),
				"usdc":     usdcStr,
			})
		}
		logf("Address: %s\nUSDC ATA: %s\nSOL:     %s (%d lamports)\nUSDC:    %s (%d atomic)\n",
			addr, ataB58, solStr, balRes.Value, usdcStr, usdcRaw)
		return nil
	},
}

func solanaDefaultKeyPath() (string, error) {
	if env := strings.TrimSpace(os.Getenv("BLAZIUM_SOLANA_KEYPAIR")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", usageErrorf("cannot resolve home directory; pass --out or --key or set BLAZIUM_SOLANA_KEYPAIR")
	}
	return filepath.Join(home, ".blazium", "solana.json"), nil
}

func solanaLoadKeypair(keyFlag string) (ed25519.PrivateKey, string, error) {
	spec := strings.TrimSpace(keyFlag)
	srcLabel := spec
	if spec == "" {
		spec = strings.TrimSpace(os.Getenv("BLAZIUM_SOLANA_KEYPAIR"))
		srcLabel = spec
	}
	if spec == "" {
		p, err := solanaDefaultKeyPath()
		if err != nil {
			return nil, "", err
		}
		spec = p
		srcLabel = p
	}
	rawText := spec
	if !strings.HasPrefix(spec, "[") {
		if _, err := os.Stat(spec); err == nil {
			b, err := os.ReadFile(spec)
			if err != nil {
				return nil, "", usageErrorf("cannot read Solana keypair %s: %v", spec, err)
			}
			rawText = strings.TrimSpace(string(b))
		} else if len(spec) < 64 {
			return nil, "", usageErrorf("Solana keypair not found at %s (run `chauffeur solana keygen` first)", spec)
		}
	}
	priv, err := solanaParseKeypairText(rawText)
	if err != nil {
		return nil, "", usageErrorf("invalid Solana keypair (%s): %v", srcLabel, err)
	}
	return priv, srcLabel, nil
}

func solanaParseKeypairText(raw string) (ed25519.PrivateKey, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("empty keypair")
	}
	if strings.HasPrefix(raw, "[") {
		var nums []int
		if err := json.Unmarshal([]byte(raw), &nums); err != nil {
			return nil, err
		}
		if len(nums) != ed25519.PrivateKeySize {
			return nil, fmt.Errorf("expected 64 key bytes, got %d", len(nums))
		}
		out := make([]byte, ed25519.PrivateKeySize)
		for i, n := range nums {
			if n < 0 || n > 255 {
				return nil, fmt.Errorf("byte %d out of range", i)
			}
			out[i] = byte(n)
		}
		return verifyEd25519KeyBytes(out)
	}
	if b, err := solanaBase58Decode(raw); err == nil && len(b) == ed25519.PrivateKeySize {
		return verifyEd25519KeyBytes(b)
	}
	if b, err := hex.DecodeString(strings.TrimPrefix(raw, "0x")); err == nil && len(b) == ed25519.PrivateKeySize {
		return verifyEd25519KeyBytes(b)
	}
	return nil, errors.New("expected 64-byte JSON array, base58, or hex keypair")
}

func verifyEd25519KeyBytes(b []byte) (ed25519.PrivateKey, error) {
	derived := ed25519.NewKeyFromSeed(b[:ed25519.SeedSize])
	if !bytes.Equal(derived[ed25519.SeedSize:], b[ed25519.SeedSize:]) {
		return nil, errors.New("keypair public half does not match seed")
	}
	return ed25519.PrivateKey(b), nil
}

func solanaRPCURL(flagVal string) (string, error) {
	raw := strings.TrimSpace(flagVal)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("BLAZIUM_SOLANA_RPC_URL"))
	}
	if raw == "" {
		raw = defaultSolanaMainnetRPC
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", usageErrorf("invalid Solana RPC URL %q", redactURL(raw))
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopbackHost(u.Hostname())) {
		return "", usageErrorf("Solana RPC URL must use https (or loopback http): %s", redactURL(raw))
	}
	return strings.TrimRight(raw, "/"), nil
}

func solanaRPC(ctx context.Context, rpcURL, method string, params any, out any) error {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rpcURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := patronHTTPClient().Do(req)
	if err != nil {
		return &networkError{err: err}
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode >= 300 {
		return fmt.Errorf("solana rpc %s failed (%d): %s", method, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("solana rpc %s returned invalid json: %w", method, err)
	}
	if env.Error != nil {
		return fmt.Errorf("solana rpc %s error %d: %s", method, env.Error.Code, env.Error.Message)
	}
	if out != nil && len(env.Result) > 0 {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

func solanaGetLatestBlockhash(ctx context.Context, rpcURL string) ([32]byte, error) {
	var out [32]byte
	var res struct {
		Value struct {
			Blockhash string `json:"blockhash"`
		} `json:"value"`
	}
	if err := solanaRPC(ctx, rpcURL, "getLatestBlockhash", []any{map[string]any{"commitment": "confirmed"}}, &res); err != nil {
		return out, err
	}
	return solanaParsePubkey(res.Value.Blockhash)
}

func solanaBase58Encode(src []byte) string {
	if len(src) == 0 {
		return ""
	}
	digits := []byte{0}
	for _, b := range src {
		carry := int(b)
		for j := range digits {
			carry += int(digits[j]) << 8
			digits[j] = byte(carry % 58)
			carry /= 58
		}
		for carry > 0 {
			digits = append(digits, byte(carry%58))
			carry /= 58
		}
	}
	var out []byte
	for _, b := range src {
		if b != 0 {
			break
		}
		out = append(out, solanaBase58Alphabet[0])
	}
	for i := len(digits) - 1; i >= 0; i-- {
		out = append(out, solanaBase58Alphabet[digits[i]])
	}
	return string(out)
}

func solanaBase58Decode(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty base58 string")
	}
	bytesOut := []byte{0}
	for i := 0; i < len(s); i++ {
		val := solanaB58Map[s[i]]
		if val < 0 {
			return nil, fmt.Errorf("invalid base58 character %q", s[i])
		}
		carry := int(val)
		for j := range bytesOut {
			carry += int(bytesOut[j]) * 58
			bytesOut[j] = byte(carry & 0xff)
			carry >>= 8
		}
		for carry > 0 {
			bytesOut = append(bytesOut, byte(carry&0xff))
			carry >>= 8
		}
	}
	zeros := 0
	for zeros < len(s) && s[zeros] == solanaBase58Alphabet[0] {
		zeros++
	}
	out := make([]byte, zeros+len(bytesOut))
	for i := 0; i < len(bytesOut); i++ {
		out[zeros+i] = bytesOut[len(bytesOut)-1-i]
	}
	if len(bytesOut) == 1 && bytesOut[0] == 0 {
		return out[:zeros], nil
	}
	return out, nil
}

func solanaParsePubkey(s string) ([32]byte, error) {
	var pk [32]byte
	b, err := solanaBase58Decode(s)
	if err != nil {
		return pk, err
	}
	if len(b) != 32 {
		return pk, fmt.Errorf("expected 32-byte Solana key, got %d", len(b))
	}
	copy(pk[:], b)
	return pk, nil
}

func solanaIsOnEd25519Curve(b [32]byte) bool {
	var le [32]byte
	copy(le[:], b[:])
	le[31] &= 0x7f
	be := make([]byte, 32)
	for i := 0; i < 32; i++ {
		be[i] = le[31-i]
	}
	y := new(big.Int).SetBytes(be)
	if y.Cmp(ed25519P) >= 0 {
		return false
	}
	y2 := new(big.Int).Mod(new(big.Int).Mul(y, y), ed25519P)
	u := new(big.Int).Mod(new(big.Int).Sub(y2, big.NewInt(1)), ed25519P)
	v := new(big.Int).Mod(new(big.Int).Add(new(big.Int).Mul(ed25519D, y2), big.NewInt(1)), ed25519P)
	if v.Sign() == 0 {
		return false
	}
	vInv := new(big.Int).ModInverse(v, ed25519P)
	if vInv == nil {
		return false
	}
	x2 := new(big.Int).Mod(new(big.Int).Mul(u, vInv), ed25519P)
	if x2.Sign() == 0 {
		return true
	}
	exp := new(big.Int).Rsh(new(big.Int).Sub(ed25519P, big.NewInt(1)), 1)
	return new(big.Int).Exp(x2, exp, ed25519P).Cmp(big.NewInt(1)) == 0
}

func solanaFindProgramAddress(seeds [][]byte, programID [32]byte) ([32]byte, error) {
	var out [32]byte
	const marker = "ProgramDerivedAddress"
	for bump := 255; bump >= 0; bump-- {
		h := sha256.New()
		for _, s := range seeds {
			h.Write(s)
		}
		h.Write([]byte{byte(bump)})
		h.Write(programID[:])
		h.Write([]byte(marker))
		copy(out[:], h.Sum(nil))
		if !solanaIsOnEd25519Curve(out) {
			return out, nil
		}
	}
	return out, errors.New("no valid PDA bump found")
}

func solanaDeriveATA(owner, mint, tokenProgram [32]byte) ([32]byte, error) {
	ataProg, _ := solanaParsePubkey(splATAProgramAddr)
	return solanaFindProgramAddress([][]byte{owner[:], tokenProgram[:], mint[:]}, ataProg)
}

func appendCompactU16(dst []byte, v int) []byte {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			return append(dst, b)
		}
		dst = append(dst, b|0x80)
	}
}

// solanaBuildSignedTransferTx builds a legacy Solana transaction performing
// CreateAssociatedTokenAccountIdempotent (when requested) and SPL Token TransferChecked.
func solanaBuildSignedTransferTx(
	payerPriv ed25519.PrivateKey,
	feePayerPubkeyB58 string,
	mintB58 string,
	recipientOwnerB58 string,
	amountAtomic uint64,
	decimals uint8,
	recentBlockhash [32]byte,
	includeCreateATA bool,
) (string, error) {
	var payerPK [32]byte
	copy(payerPK[:], payerPriv.Public().(ed25519.PublicKey))
	mintPK, err := solanaParsePubkey(mintB58)
	if err != nil {
		return "", err
	}
	recipientOwnerPK, err := solanaParsePubkey(recipientOwnerB58)
	if err != nil {
		return "", err
	}
	tokProgPK, _ := solanaParsePubkey(splTokenProgramAddr)
	ataProgPK, _ := solanaParsePubkey(splATAProgramAddr)
	sysProgPK, _ := solanaParsePubkey(solanaSystemProgramAddr)

	sourceATA, err := solanaDeriveATA(payerPK, mintPK, tokProgPK)
	if err != nil {
		return "", err
	}
	destATA, err := solanaDeriveATA(recipientOwnerPK, mintPK, tokProgPK)
	if err != nil {
		return "", err
	}

	feePayerPK := payerPK
	sponsoredFeePayer := false
	if strings.TrimSpace(feePayerPubkeyB58) != "" {
		fp, err := solanaParsePubkey(feePayerPubkeyB58)
		if err != nil {
			return "", err
		}
		if fp != payerPK {
			feePayerPK = fp
			sponsoredFeePayer = true
		}
	}

	type accMeta struct {
		key      [32]byte
		signer   bool
		writable bool
	}
	accounts := make([]accMeta, 0, 8)
	if sponsoredFeePayer {
		accounts = append(accounts,
			accMeta{key: feePayerPK, signer: true, writable: true},
			accMeta{key: payerPK, signer: true, writable: true},
		)
	} else {
		accounts = append(accounts, accMeta{key: payerPK, signer: true, writable: true})
	}
	accounts = append(accounts,
		accMeta{key: sourceATA, signer: false, writable: true},
		accMeta{key: destATA, signer: false, writable: true},
		accMeta{key: mintPK, signer: false, writable: false},
	)
	if includeCreateATA {
		accounts = append(accounts,
			accMeta{key: recipientOwnerPK, signer: false, writable: false},
			accMeta{key: sysProgPK, signer: false, writable: false},
			accMeta{key: tokProgPK, signer: false, writable: false},
			accMeta{key: ataProgPK, signer: false, writable: false},
		)
	} else {
		accounts = append(accounts, accMeta{key: tokProgPK, signer: false, writable: false})
	}

	idxOf := func(k [32]byte) byte {
		for i, a := range accounts {
			if a.key == k {
				return byte(i)
			}
		}
		return 0
	}

	numReqSigners := 1
	payerSigSlot := 0
	if sponsoredFeePayer {
		numReqSigners = 2
		payerSigSlot = 1
	}

	var msg []byte
	msg = append(msg, byte(numReqSigners), 0, byte(len(accounts)-numReqSigners))
	// Mark read-only non-signers accurately.
	readOnlyNonSigners := byte(2)
	if includeCreateATA {
		readOnlyNonSigners = 5
	}
	msg[2] = readOnlyNonSigners
	msg = appendCompactU16(msg, len(accounts))
	for _, a := range accounts {
		msg = append(msg, a.key[:]...)
	}
	msg = append(msg, recentBlockhash[:]...)

	ixCount := 1
	if includeCreateATA {
		ixCount = 2
	}
	msg = appendCompactU16(msg, ixCount)

	if includeCreateATA {
		// CreateAssociatedTokenAccountIdempotent (instruction byte 1)
		msg = append(msg, idxOf(ataProgPK))
		ixAcc := []byte{
			idxOf(feePayerPK),
			idxOf(destATA),
			idxOf(recipientOwnerPK),
			idxOf(mintPK),
			idxOf(sysProgPK),
			idxOf(tokProgPK),
		}
		msg = appendCompactU16(msg, len(ixAcc))
		msg = append(msg, ixAcc...)
		msg = appendCompactU16(msg, 1)
		msg = append(msg, 1)
	}

	// SPL Token TransferChecked (instruction 12 + amount u64 LE + decimals u8)
	msg = append(msg, idxOf(tokProgPK))
	txAcc := []byte{idxOf(sourceATA), idxOf(mintPK), idxOf(destATA), idxOf(payerPK)}
	msg = appendCompactU16(msg, len(txAcc))
	msg = append(msg, txAcc...)
	var data [10]byte
	data[0] = 12
	binary.LittleEndian.PutUint64(data[1:9], amountAtomic)
	data[9] = decimals
	msg = appendCompactU16(msg, len(data))
	msg = append(msg, data[:]...)

	sigs := make([][64]byte, numReqSigners)
	copy(sigs[payerSigSlot][:], ed25519.Sign(payerPriv, msg))

	var tx []byte
	tx = appendCompactU16(tx, numReqSigners)
	for i := range sigs {
		tx = append(tx, sigs[i][:]...)
	}
	tx = append(tx, msg...)
	return base64.StdEncoding.EncodeToString(tx), nil
}

func solanaSignChannelVoucher(priv ed25519.PrivateKey, channelUID string, cumulativeAtomic, nonce uint64) string {
	var msg [50]byte
	chHash := sha256.Sum256([]byte("blazium:channel:v1:" + channelUID))
	copy(msg[:32], chHash[:])
	binary.LittleEndian.PutUint64(msg[32:40], cumulativeAtomic)
	binary.LittleEndian.PutUint64(msg[40:48], nonce)
	binary.LittleEndian.PutUint16(msg[48:50], solanaVoucherVersion)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg[:]))
}
