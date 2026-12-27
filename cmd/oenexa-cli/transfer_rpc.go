package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/rpc"
)

// parseONXCToNano converts an unsigned decimal ONXC string into exact nano-ONXC
// without IEEE-754 floating-point precision loss (1 ONXC = 1_000_000_000 nano-ONXC).
func parseONXCToNano(raw string) (uint64, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, fmt.Errorf("invalid ONXC amount %q", raw)
	}
	if strings.ContainsAny(s, "eE") {
		return 0, fmt.Errorf("scientific notation is not permitted in ONXC amounts: %q", raw)
	}

	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("invalid decimal amount %q", raw)
	}
	wholeStr := parts[0]
	if wholeStr == "" {
		wholeStr = "0"
	}
	for i := 0; i < len(wholeStr); i++ {
		if wholeStr[i] < '0' || wholeStr[i] > '9' {
			return 0, fmt.Errorf("invalid digit in amount %q", raw)
		}
	}
	whole, err := strconv.ParseUint(wholeStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("amount out of range %q: %w", raw, err)
	}
	if whole > math.MaxUint64/core.OneONXC {
		return 0, fmt.Errorf("amount exceeds uint64 nano-ONXC range: %q", raw)
	}
	nano := whole * core.OneONXC

	if len(parts) == 2 {
		fracStr := parts[1]
		if len(fracStr) == 0 || len(fracStr) > 9 {
			return 0, fmt.Errorf("fractional ONXC supports 1..9 decimals, got %q", raw)
		}
		for i := 0; i < len(fracStr); i++ {
			if fracStr[i] < '0' || fracStr[i] > '9' {
				return 0, fmt.Errorf("invalid fractional digit in %q", raw)
			}
		}
		padded := fracStr + strings.Repeat("0", 9-len(fracStr))
		frac, err := strconv.ParseUint(padded, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid fractional value in %q: %w", raw, err)
		}
		if nano > math.MaxUint64-frac {
			return 0, fmt.Errorf("amount overflows uint64 nano-ONXC: %q", raw)
		}
		nano += frac
	}

	if nano == 0 {
		return 0, errors.New("amount must be greater than zero")
	}
	return nano, nil
}

func runTransferCLI(args []string) error {
	fs := flag.NewFlagSet("transfer", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ks := fs.String("keystore", "", "encrypted keystore path")
	pw := fs.String("password", "", "keystore password (or ONXC_PASSWORD env)")
	to := fs.String("to", "", "recipient address")
	amt := fs.String("amount", "", "transfer amount in ONXC")
	rpcURL := fs.String("rpc", defaultRPCURL, "JSON-RPC endpoint")
	tok := fs.String("rpc-token", "", "Bearer auth token (or ONXC_RPC_TOKEN env)")
	chainID := fs.Uint64("chain-id", 0, "override target Chain ID (auto-detected from RPC if 0)")
	memo := fs.String("memo", "", "optional UTF-8 payment reference memo (max 256 bytes)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := *tok
	if token == "" {
		token = os.Getenv("ONXC_RPC_TOKEN")
	}

	if *ks != "" {
		password := *pw
		if password == "" {
			password = os.Getenv("ONXC_PASSWORD")
		}
		wallet, err := loadWalletFromKeystore(*ks, password)
		if err != nil {
			return err
		}
		defer wallet.Zeroize()
		return transferWithWalletAndMemo(wallet, *to, *amt, *rpcURL, token, *chainID, *memo)
	}

	if len(args) < 3 {
		return errors.New("usage: oenexa-cli transfer --keystore <path> --to <addr> --amount <onxc> [--rpc <url>]")
	}
	fmt.Fprintln(os.Stderr, "WARNING: passing raw private keys on argv exposes secrets in process listings; prefer --keystore")
	rURL, rTok := parseCommonFlags(args[3:])
	handleTransfer(args[0], args[1], args[2], rURL, rTok)
	return nil
}

func handleTransfer(privKeyHex, toAddrHex, amountStr, rpcURL string, tokens ...string) {
	privKeyHex = strings.TrimPrefix(privKeyHex, "0x")
	privKey, err := hex.DecodeString(privKeyHex)
	if len(privKey) > 0 {
		defer clear(privKey)
	}
	if err != nil || len(privKey) != crypto.PrivateKeySize {
		fmt.Printf("Error: Invalid ML-DSA-65 private key (expected %d bytes hex)\n", crypto.PrivateKeySize)
		return
	}

	wallet, err := crypto.WalletFromPrivateKey(privKey)
	if err != nil {
		fmt.Printf("Error recovering wallet from private key: %v\n", err)
		return
	}
	defer wallet.Zeroize()

	token := os.Getenv("ONXC_RPC_TOKEN")
	if len(tokens) > 0 && tokens[0] != "" {
		token = tokens[0]
	}
	if err := transferWithWallet(wallet, toAddrHex, amountStr, rpcURL, token); err != nil {
		fmt.Printf("Error: %v\n", err)
	}
}

func parseWitnessParam(target string) (interface{}, error) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return nil, errors.New("leaf index or commitment hex is required")
	}
	if n, err := strconv.ParseUint(trimmed, 10, 32); err == nil {
		return uint32(n), nil
	}
	clean := strings.TrimPrefix(strings.TrimPrefix(trimmed, "0x"), "0X")
	raw, err := hex.DecodeString(clean)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("target must be a uint32 leaf index or 32-byte commitment hex")
	}
	return "0x" + strings.ToLower(clean), nil
}

func extractJSONUint64(raw json.RawMessage, field string) (uint64, error) {
	var data map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&data); err != nil {
		return 0, err
	}
	v, ok := data[field]
	if !ok {
		return 0, nil
	}
	switch n := v.(type) {
	case json.Number:
		s := n.String()
		if strings.ContainsAny(s, ".eE-") {
			return 0, fmt.Errorf("non-integer %s value %q", field, s)
		}
		return strconv.ParseUint(s, 10, 64)
	case string:
		return strconv.ParseUint(strings.TrimSpace(n), 10, 64)
	case float64:
		if n < 0 {
			return 0, fmt.Errorf("negative %s value", field)
		}
		return uint64(n), nil
	case uint64:
		return n, nil
	default:
		return 0, fmt.Errorf("unexpected type %T for %s", v, field)
	}
}

func resolveChainID(rpcURL, rpcToken string, override uint64) uint64 {
	if override > 0 {
		return override
	}
	if res, err := callRPCWithAuth(rpcURL, rpcToken, "onxc_chainInfo", nil); err == nil {
		if id, uErr := extractJSONUint64(res, "chain_id"); uErr == nil && id > 0 {
			return id
		}
	}
	return core.ChainID
}

func transferWithWallet(wallet *crypto.Wallet, toAddrHex, amountStr, rpcURL, rpcToken string) error {
	return transferWithWalletAndChainID(wallet, toAddrHex, amountStr, rpcURL, rpcToken, 0)
}

func transferWithWalletAndChainID(wallet *crypto.Wallet, toAddrHex, amountStr, rpcURL, rpcToken string, chainIDOverride uint64) error {
	return transferWithWalletAndMemo(wallet, toAddrHex, amountStr, rpcURL, rpcToken, chainIDOverride, "")
}

func transferWithWalletAndMemo(wallet *crypto.Wallet, toAddrHex, amountStr, rpcURL, rpcToken string, chainIDOverride uint64, memo string) error {
	if len(memo) > 256 {
		return errors.New("transfer memo exceeds 256 bytes")
	}
	toAddr, err := crypto.HexToAddress(toAddrHex)
	if err != nil {
		return fmt.Errorf("invalid recipient address: %w", err)
	}

	amountNano, err := parseONXCToNano(amountStr)
	if err != nil {
		return err
	}
	chainID := resolveChainID(rpcURL, rpcToken, chainIDOverride)

	nonceRes, err := callRPCWithAuth(rpcURL, rpcToken, "onxc_getTransactionCount", []string{crypto.AddressToHex(wallet.Address)})
	if err != nil {
		return fmt.Errorf("query account nonce: %w", err)
	}
	nonce, err := extractJSONUint64(nonceRes, "nonce")
	if err != nil {
		return fmt.Errorf("decode account nonce: %w", err)
	}

	gasPrice := core.MinGasPrice + 10
	if gasRes, err := callRPCWithAuth(rpcURL, rpcToken, "onxc_gasPrice", nil); err == nil {
		if bf, uErr := extractJSONUint64(gasRes, "base_fee"); uErr == nil && bf >= core.MinGasPrice {
			gasPrice = bf + 5
		}
	}

	tx := core.NewTransfer(wallet.Address, toAddr, wallet.PublicKey, nonce, amountNano, gasPrice)
	tx.ChainID = chainID
	if memo != "" {
		tx.Data = []byte(memo)
	}
	if err := tx.Sign(wallet.PrivateKey); err != nil {
		return fmt.Errorf("sign transaction with ML-DSA-65: %w", err)
	}

	encoded, err := rpc.GobEncodeTx(tx)
	if err != nil {
		return fmt.Errorf("encode transaction: %w", err)
	}

	sendRes, err := callRPCWithAuth(rpcURL, rpcToken, "onxc_sendRawTransaction", []string{hex.EncodeToString(encoded)})
	if err != nil {
		return fmt.Errorf("transaction rejected by network: %w", err)
	}

	var sendData map[string]string
	if err := json.Unmarshal(sendRes, &sendData); err != nil {
		return fmt.Errorf("decode broadcast response: %w", err)
	}

	fmt.Println("================================================================================")
	fmt.Println("                  OENEXA Transaction Broadcast Succeeded!                       ")
	fmt.Println("================================================================================")
	fmt.Printf("Transaction Hash: %s\n", sendData["tx_hash"])
	fmt.Printf("From            : %s\n", crypto.AddressToHex(wallet.Address))
	fmt.Printf("To              : %s\n", crypto.AddressToHex(toAddr))
	fmt.Printf("Amount          : %s ONXC (%d nano-ONXC)\n", amountStr, amountNano)
	fmt.Printf("Nonce           : %d\n", nonce)
	fmt.Printf("Gas Price       : %d nano-ONXC/gas\n", gasPrice)
	fmt.Println("================================================================================")
	fmt.Println("Transaction is now in the mempool and gossiping across P2P validator mesh.")
	return nil
}

func callRPC(rawURL, method string, params interface{}) (json.RawMessage, error) {
	return callRPCWithAuth(rawURL, os.Getenv("ONXC_RPC_TOKEN"), method, params)
}

var rpcHTTPClient = &http.Client{Timeout: 15 * time.Second}

func callRPCWithAuth(rawURL, authToken, method string, params interface{}) (json.RawMessage, error) {
	u, err := url.ParseRequestURI(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid RPC URL %q", rawURL)
	}
	reqBody, err := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, fmt.Errorf("encode RPC request: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, u.String(), bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}

	// #nosec G107 -- CLI operator-specified RPC URL validated for http/https scheme
	resp, err := rpcHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("node unreachable at %s: %w", rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, rawURL, strings.TrimSpace(string(rawResp)))
	}

	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}

	if err := json.Unmarshal(rawResp, &r); err != nil {
		return nil, fmt.Errorf("invalid response from node: %w", err)
	}

	if r.Error != nil {
		return nil, fmt.Errorf("[%d] %s", r.Error.Code, r.Error.Message)
	}

	return r.Result, nil
}
