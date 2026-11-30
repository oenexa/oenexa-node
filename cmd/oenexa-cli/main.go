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
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/rpc"
)

var defaultRPCURL = "http://127.0.0.1:8545"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		return
	}

	command := os.Args[1]

	switch command {
	case "keygen":
		handleKeygen(os.Args[2:])
	case "recover":
		handleRecover(os.Args[2:])
	case "balance":
		if len(os.Args) < 3 {
			fmt.Println("Usage: oenexa-cli balance <address> [--rpc <url>] [--rpc-token <tok>]")
			return
		}
		rpcURL, token, _, _ := parseCommonFlags(os.Args[3:])
		handleBalance(os.Args[2], rpcURL, token)
	case "transfer":
		if err := runTransferCLI(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	case "info":
		rpcURL, token, _, _ := parseCommonFlags(os.Args[2:])
		handleInfo(rpcURL, token)
	default:
		printUsage()
	}
}

func printUsage() {
	fmt.Println("OENEXA Post-Quantum Wallet & Node CLI (Native Coin: ONXC)")
	fmt.Println("Usage:")
	fmt.Println("  oenexa-cli keygen [--keystore <path> --password <pw>] [--backup] - Generate an ML-DSA-65 wallet")
	fmt.Println("  oenexa-cli recover --phrase <key> [--passphrase <p>] [--keystore <path>] - Recover wallet from backup")
	fmt.Println("  oenexa-cli balance <address> [--rpc <url>] [--rpc-token <tok>]   - Check ONXC balance")
	fmt.Println("  oenexa-cli transfer [--keystore <path> --to <addr> --amount <onxc>] - Sign via keystore & broadcast")
	fmt.Println("  oenexa-cli transfer <priv_key_hex> <to> <amount> [--rpc <url>]   - Legacy raw-key transfer")
	fmt.Println("  oenexa-cli info [--rpc <url>] [--rpc-token <tok>]                - Query node sync and chain status")
}

func getRPCFlag(args []string) string {
	rpcURL, _, _, _ := parseCommonFlags(args)
	return rpcURL
}

func parseCommonFlags(args []string) (rpcURL, rpcToken, ksPath, password string) {
	fs := flag.NewFlagSet("cli", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	r := fs.String("rpc", defaultRPCURL, "JSON-RPC endpoint URL")
	tok := fs.String("rpc-token", "", "Bearer auth token (or ONXC_RPC_TOKEN env)")
	ks := fs.String("keystore", "", "encrypted keystore file path")
	pw := fs.String("password", "", "keystore password (or ONXC_PASSWORD env)")
	_ = fs.Parse(args)
	rpcToken = *tok
	if rpcToken == "" {
		rpcToken = os.Getenv("ONXC_RPC_TOKEN")
	}
	password = *pw
	if password == "" {
		password = os.Getenv("ONXC_PASSWORD")
	}
	return *r, rpcToken, *ks, password
}

func loadWalletFromKeystore(ksPath, password string) (*crypto.Wallet, error) {
	if strings.TrimSpace(ksPath) == "" {
		return nil, errors.New("keystore path is required")
	}
	if password == "" {
		return nil, errors.New("keystore password is required (--password or ONXC_PASSWORD)")
	}
	return keystore.Decrypt(ksPath, password)
}

func handleKeygen(args ...[]string) {
	var extra []string
	if len(args) > 0 {
		extra = args[0]
	}
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ks := fs.String("keystore", "", "save encrypted wallet to keystore file")
	pw := fs.String("password", "", "keystore password (or ONXC_PASSWORD env)")
	useBackup := fs.Bool("backup", false, "generate deterministic checksummed backup phrase")
	passphrase := fs.String("passphrase", "", "optional backup passphrase")
	_ = fs.Parse(extra)

	var wallet *crypto.Wallet
	var backup string
	var err error
	if *useBackup {
		backup, wallet, err = crypto.GenerateRecoverableWallet(*passphrase)
	} else {
		wallet, err = crypto.NewWallet()
	}
	if err != nil {
		fmt.Printf("Error: Failed to generate wallet: %v\n", err)
		return
	}
	defer wallet.Zeroize()

	if *ks != "" {
		password := *pw
		if password == "" {
			password = os.Getenv("ONXC_PASSWORD")
		}
		if password == "" {
			fmt.Println("Error: --password or ONXC_PASSWORD is required when writing --keystore")
			return
		}
		if err := keystore.Encrypt(*ks, password, wallet); err != nil {
			fmt.Printf("Error saving keystore: %v\n", err)
			return
		}
		fmt.Printf("Encrypted keystore written to: %s\n", *ks)
	}

	fmt.Println("================================================================================")
	fmt.Println("              OENEXA Post-Quantum Wallet Generated (ML-DSA-65)                  ")
	fmt.Println("================================================================================")
	fmt.Printf("Address     : %s\n", crypto.AddressToHex(wallet.Address))
	fmt.Printf("Public Key  : %s\n", hex.EncodeToString(wallet.PublicKey))
	if *ks == "" {
		fmt.Printf("Private Key : %s\n", hex.EncodeToString(wallet.PrivateKey))
	}
	if backup != "" {
		fmt.Printf("Backup Key  : %s\n", backup)
	}
	fmt.Println("================================================================================")
	fmt.Println("CRITICAL: Keep your private key / keystore password confidential.")
}

func handleRecover(args []string) {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	phrase := fs.String("phrase", "", "checksummed recovery key")
	passphrase := fs.String("passphrase", "", "optional backup passphrase")
	ks := fs.String("keystore", "", "optional keystore path to save recovered wallet")
	pw := fs.String("password", "", "keystore password (or ONXC_PASSWORD env)")
	_ = fs.Parse(args)

	if strings.TrimSpace(*phrase) == "" {
		fmt.Println("Error: --phrase is required")
		return
	}
	w, err := crypto.RecoverWalletFromBackup(*phrase, *passphrase)
	if err != nil {
		fmt.Printf("Error: Recovery failed: %v\n", err)
		return
	}
	defer w.Zeroize()

	if *ks != "" {
		password := *pw
		if password == "" {
			password = os.Getenv("ONXC_PASSWORD")
		}
		if err := keystore.Encrypt(*ks, password, w); err != nil {
			fmt.Printf("Error saving keystore: %v\n", err)
			return
		}
		fmt.Printf("Recovered keystore saved to %s\n", *ks)
	}
	fmt.Printf("Recovered Address: %s\n", crypto.AddressToHex(w.Address))
}

func handleInfo(rpcURL string, tokens ...string) {
	token := os.Getenv("ONXC_RPC_TOKEN")
	if len(tokens) > 0 && tokens[0] != "" {
		token = tokens[0]
	}
	res, err := callRPCWithAuth(rpcURL, token, "onxc_chainInfo", nil)
	if err != nil {
		fmt.Printf("Error querying node: %v\n", err)
		return
	}

	var info rpc.ChainInfo
	if err := json.Unmarshal(res, &info); err != nil {
		fmt.Printf("Error parsing chain info: %v\n", err)
		return
	}

	fmt.Println("=== OENEXA Node Status ===")
	fmt.Printf("Network     : OENEXA (Chain ID %d)\n", info.ChainID)
	fmt.Printf("Node Version: %s\n", info.Version)
	fmt.Printf("Chain Height: %d blocks\n", info.Height)
	fmt.Printf("Tip Hash    : %s\n", info.TipHash)
	fmt.Printf("Peer Count  : %d peers\n", info.PeerCount)
	fmt.Printf("Mempool     : %d pending transactions\n", info.MempoolLen)
	fmt.Printf("Ticker      : %s\n", info.Ticker)
}

func handleBalance(addrStr, rpcURL string, tokens ...string) {
	token := os.Getenv("ONXC_RPC_TOKEN")
	if len(tokens) > 0 && tokens[0] != "" {
		token = tokens[0]
	}
	addrStr = strings.TrimPrefix(addrStr, "0x")
	res, err := callRPCWithAuth(rpcURL, token, "onxc_getBalance", []string{addrStr})
	if err != nil {
		fmt.Printf("Error querying balance: %v\n", err)
		return
	}

	var data map[string]interface{}
	if err := json.Unmarshal(res, &data); err != nil {
		fmt.Printf("Error decoding balance: %v\n", err)
		return
	}

	var balNano uint64
	if v, ok := data["balance_nano_onxc"]; ok {
		switch n := v.(type) {
		case float64:
			balNano = uint64(n)
		case uint64:
			balNano = n
		}
	}
	balONXC := float64(balNano) / float64(core.OneONXC)

	fmt.Println("=== OENEXA Balance ===")
	fmt.Printf("Address : %s\n", addrStr)
	fmt.Printf("Balance : %.9f ONXC (%d nano-ONXC)\n", balONXC, balNano)
}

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
		return transferWithWallet(wallet, *to, *amt, *rpcURL, token)
	}

	if len(args) < 3 {
		return errors.New("usage: oenexa-cli transfer --keystore <path> --to <addr> --amount <onxc> [--rpc <url>]")
	}
	fmt.Fprintln(os.Stderr, "WARNING: passing raw private keys on argv exposes secrets in process listings; prefer --keystore")
	rURL, rTok, _, _ := parseCommonFlags(args[3:])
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

func transferWithWallet(wallet *crypto.Wallet, toAddrHex, amountStr, rpcURL, rpcToken string) error {
	toAddr, err := crypto.HexToAddress(toAddrHex)
	if err != nil {
		return fmt.Errorf("invalid recipient address: %w", err)
	}

	amountNano, err := parseONXCToNano(amountStr)
	if err != nil {
		return err
	}

	nonceRes, err := callRPCWithAuth(rpcURL, rpcToken, "onxc_getTransactionCount", []string{crypto.AddressToHex(wallet.Address)})
	if err != nil {
		return fmt.Errorf("query account nonce: %w", err)
	}
	var nonceData map[string]interface{}
	_ = json.Unmarshal(nonceRes, &nonceData)
	var nonce uint64
	if v, ok := nonceData["nonce"]; ok {
		switch n := v.(type) {
		case float64:
			nonce = uint64(n)
		case uint64:
			nonce = n
		}
	}

	gasRes, err := callRPCWithAuth(rpcURL, rpcToken, "onxc_gasPrice", nil)
	gasPrice := uint64(core.MinGasPrice + 10)
	if err == nil {
		var gasData map[string]interface{}
		_ = json.Unmarshal(gasRes, &gasData)
		if v, ok := gasData["base_fee"]; ok {
			var bf uint64
			switch n := v.(type) {
			case float64:
				bf = uint64(n)
			case uint64:
				bf = n
			}
			if bf >= core.MinGasPrice {
				gasPrice = bf + 5
			}
		}
	}

	tx := core.NewTransfer(wallet.Address, toAddr, wallet.PublicKey, nonce, amountNano, gasPrice)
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
	_ = json.Unmarshal(sendRes, &sendData)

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

func callRPCWithAuth(rawURL, authToken, method string, params interface{}) (json.RawMessage, error) {
	u, err := url.ParseRequestURI(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid RPC URL %q", rawURL)
	}
	reqBody, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})

	req, err := http.NewRequest(http.MethodPost, u.String(), bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	// #nosec G107 -- CLI operator-specified RPC URL validated for http/https scheme
	resp, err := client.Do(req)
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
