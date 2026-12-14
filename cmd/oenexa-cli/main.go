package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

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
	case "security":
		rpcURL, token, _, _ := parseCommonFlags(os.Args[2:])
		handleSecurity(rpcURL, token)
	case "witness":
		if len(os.Args) < 3 {
			fmt.Println("Usage: oenexa-cli witness <leaf_index_or_commitment_hex> [--rpc <url>] [--rpc-token <tok>]")
			return
		}
		rpcURL, token, _, _ := parseCommonFlags(os.Args[3:])
		handleWitness(os.Args[2], rpcURL, token)
	default:
		printUsage()
	}
}

func printUsage() {
	fmt.Println("OENEXA ONX Chain Wallet & Node CLI (Native Coin: ONXC)")
	fmt.Println("Usage:")
	fmt.Println("  oenexa-cli keygen [--keystore <path> --password <pw>] [--backup] - Generate an ML-DSA-65 wallet")
	fmt.Println("  oenexa-cli recover --phrase <key> [--passphrase <p>] [--keystore <path>] - Recover wallet from backup")
	fmt.Println("  oenexa-cli balance <address> [--rpc <url>] [--rpc-token <tok>]   - Check ONXC balance")
	fmt.Println("  oenexa-cli transfer [--keystore <path> --to <addr> --amount <onxc>] - Sign via keystore & broadcast")
	fmt.Println("  oenexa-cli transfer <priv_key_hex> <to> <amount> [--rpc <url>]   - Legacy raw-key transfer")
	fmt.Println("  oenexa-cli info [--rpc <url>] [--rpc-token <tok>]                - Query node sync and chain status")
	fmt.Println("  oenexa-cli security [--rpc <url>] [--rpc-token <tok>]            - Query PQC & shielded pool verifier status")
	fmt.Println("  oenexa-cli witness <idx|cmHex> [--rpc <url>] [--rpc-token <tok>] - Query shielded Merkle inclusion witness")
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

	fmt.Println("=== ONX Chain Node Status ===")
	fmt.Printf("Network     : ONX Chain (Chain ID %d)\n", info.ChainID)
	fmt.Printf("Node Version: %s\n", info.Version)
	fmt.Printf("Chain Height: %d blocks\n", info.Height)
	fmt.Printf("Tip Hash    : %s\n", info.TipHash)
	fmt.Printf("Peer Count  : %d peers\n", info.PeerCount)
	fmt.Printf("Mempool     : %d pending transactions\n", info.MempoolLen)
	fmt.Printf("Ticker      : %s\n", info.Ticker)
}

func handleSecurity(rpcURL string, tokens ...string) {
	token := os.Getenv("ONXC_RPC_TOKEN")
	if len(tokens) > 0 && tokens[0] != "" {
		token = tokens[0]
	}
	res, err := callRPCWithAuth(rpcURL, token, "onxc_getQuantumSecurityReport", nil)
	if err != nil {
		fmt.Printf("Error querying security telemetry: %v\n", err)
		return
	}
	var report rpc.QuantumSecurityReport
	if err := json.Unmarshal(res, &report); err != nil {
		fmt.Printf("Error decoding security report: %v\n", err)
		return
	}
	fmt.Println("=== ONX Chain Quantum & ZK Security Telemetry ===")
	fmt.Printf("Network          : %s (Chain ID %d)\n", report.Network, report.ChainID)
	fmt.Printf("Height           : %d\n", report.Height)
	fmt.Printf("Quantum Level    : %s\n", report.QuantumSecurityLevel)
	fmt.Printf("Consensus State  : %s (%d active validators)\n", report.ValidatorConsensusState, report.ActiveValidators)
	fmt.Printf("Shielded Active  : %v (%s)\n", report.ShieldedPoolActive, report.ShieldedProofSystem)
}

func handleWitness(target, rpcURL string, tokens ...string) {
	token := os.Getenv("ONXC_RPC_TOKEN")
	if len(tokens) > 0 && tokens[0] != "" {
		token = tokens[0]
	}
	param, err := parseWitnessParam(target)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	res, err := callRPCWithAuth(rpcURL, token, "onxc_getShieldedWitness", []interface{}{param})
	if err != nil {
		fmt.Printf("Error querying shielded witness: %v\n", err)
		return
	}
	var out map[string]interface{}
	if err := json.Unmarshal(res, &out); err != nil {
		fmt.Printf("Error decoding witness response: %v\n", err)
		return
	}
	fmt.Println("=== ONX Chain Shielded Commitment Witness ===")
	fmt.Printf("Leaf Index : %v\n", out["leaf_index"])
	fmt.Printf("Commitment : %v\n", out["commitment"])
	fmt.Printf("Tree Root  : %v\n", out["tree_root"])
	fmt.Printf("Verified   : %v\n", out["verified"])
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
