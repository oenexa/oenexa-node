// cmd/node is the OENEXA node binary.
//
// Usage:
//
//	oenexa-node start # run a full node
//	oenexa-node wallet new # generate a new wallet
//	oenexa-node wallet show # display the address in the keystore
//	oenexa-node tx send --to <addr> --amount X # broadcast a signed transfer
//	oenexa-node query balance --address <addr> # query an address balance via RPC
//	oenexa-node query chain # query chain status via RPC
//	oenexa-node version # print version information
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/node"
	"github.com/oenexa/oenexa/internal/shielded"
	"github.com/oenexa/oenexa/internal/upgrade"
)

// ─────────────────────────────────────────────────────────────────────────────
// Root command
// ─────────────────────────────────────────────────────────────────────────────

var rootCmd = &cobra.Command{
	Use:     "oenexa-node",
	Aliases: []string{"oenexa-node"},
	Short:   "OENEXA (ONXC) full node — quantum-resistant, privacy-preserving Layer-1 blockchain",
	Long: `OENEXA (ONXC) — Open Network for the Next Generation Coin.
A quantum-resistant, privacy-preserving Layer-1 blockchain with native Dual-Pool architecture.

Cryptography: ML-DSA-65 (FIPS 204) | ML-KEM-768 (FIPS 203) | SHA-3-256 (FIPS 202) | AES-256-GCM
Shielded privacy: Note commitments, nullifiers, selective viewing keys
Turnstile: Strict supply conservation invariant (Transparent + Shielded == Total)
Fee model: EIP-1559 ultra-low (burn + tip)
Block time: 2 seconds
Hard cap: 100,000,000 ONXC`,
}

// ─────────────────────────────────────────────────────────────────────────────
// Shared flags
// ─────────────────────────────────────────────────────────────────────────────

var (
	flagConfig   string
	flagDataDir  string
	flagKeystore string
	flagPassword string
	flagRPCAddr  string
	flagRPCToken string
)

func init() {
	rootCmd.PersistentFlags().StringVar(&flagConfig, "config", "", "path to a TOML config file")
	rootCmd.PersistentFlags().StringVar(&flagDataDir, "datadir", "", "override data directory (default: ~/.onxc)")
	rootCmd.PersistentFlags().StringVar(&flagKeystore, "keystore", "", "override keystore file path")
	rootCmd.PersistentFlags().StringVar(&flagPassword, "password", "", "keystore password (avoid using on CLI; prefer ONXC_PASSWORD env var)")
	rootCmd.PersistentFlags().StringVar(&flagRPCAddr, "rpc", "http://127.0.0.1:8545", "RPC endpoint for query/tx commands")
	rootCmd.PersistentFlags().StringVar(&flagRPCToken, "rpc-token", "", "RPC Bearer auth token (or ONXC_RPC_TOKEN env var)")

	rootCmd.AddCommand(startCmd)
	rootCmd.AddCommand(walletCmd)
	rootCmd.AddCommand(txCmd)
	rootCmd.AddCommand(queryCmd)
	rootCmd.AddCommand(dbCmd)
	rootCmd.AddCommand(versionCmd)
}

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node start
// ─────────────────────────────────────────────────────────────────────────────

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start the full node",
	Long: `Start a OENEXA full node.

The node will:
  • Connect to bootstrap peers and sync the chain
  • Validate and relay transactions and blocks
  • Optionally mine blocks (--miner)
  • Serve a JSON-RPC API (--rpc-listen)
  • Expose Prometheus metrics (--metrics)`,
	RunE: runStart,
}

var (
	flagMiner      bool
	flagRPCListen  string
	flagP2PListen  string
	flagMetrics    bool
	flagMetricAddr string
	flagTestnet    bool
)

func init() {
	startCmd.Flags().BoolVar(&flagMiner, "miner", false, "enable block production (validator mode)")
	startCmd.Flags().StringVar(&flagRPCListen, "rpc-listen", "", "JSON-RPC listen address (default: 127.0.0.1:8545)")
	startCmd.Flags().StringVar(&flagP2PListen, "p2p-listen", "", "P2P TCP listen address (default: 0.0.0.0:8765)")
	startCmd.Flags().BoolVar(&flagMetrics, "metrics", false, "enable Prometheus /metrics endpoint")
	startCmd.Flags().StringVar(&flagMetricAddr, "metrics-addr", "0.0.0.0:9090", "Prometheus listen address")
	startCmd.Flags().BoolVar(&flagTestnet, "testnet", false, "use testnet defaults")
}

func runStart(_ *cobra.Command, _ []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	// CLI flag overrides.
	if flagDataDir != "" {
		cfg.Node.DataDir = flagDataDir
	}
	if flagMiner {
		cfg.Node.MinerEnabled = true
	}
	if flagRPCListen != "" {
		cfg.RPC.ListenAddr = flagRPCListen
	}
	if flagP2PListen != "" {
		cfg.P2P.ListenAddr = flagP2PListen
	}
	if flagMetrics {
		cfg.Metrics.Enabled = true
		if flagMetricAddr != "" {
			cfg.Metrics.ListenAddr = flagMetricAddr
		}
	}

	if err := node.ConfigureLogging(cfg.Node.LogLevel); err != nil {
		return fmt.Errorf("configure logging: %w", err)
	}

	password := resolvePassword()

	n, err := node.New(cfg, password)
	if err != nil {
		return fmt.Errorf("init node: %w", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	printBanner()
	n.Start(ctx)
	return nil
}

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node wallet
// ─────────────────────────────────────────────────────────────────────────────

var walletCmd = &cobra.Command{
	Use:   "wallet",
	Short: "Wallet management commands",
}

var walletNewCmd = &cobra.Command{
	Use:   "new",
	Short: "Generate a new ML-DSA-65 wallet and save an encrypted keystore file",
	RunE: func(_ *cobra.Command, _ []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if flagDataDir != "" {
			cfg.Node.DataDir = flagDataDir
		}

		password := resolvePassword()
		if password == "" {
			return fmt.Errorf("password required (--password or ONXC_PASSWORD env var)")
		}

		ksPath := resolvePath(cfg.Node.DataDir, cfg.Node.KeystoreFile)
		if _, statErr := os.Stat(ksPath); statErr == nil {
			return fmt.Errorf("keystore already exists at %s — delete it first if you want a new wallet", ksPath)
		}

		w, err := crypto.NewWallet()
		if err != nil {
			return fmt.Errorf("generate wallet: %w", err)
		}
		if err := keystore.Encrypt(ksPath, password, w); err != nil {
			return fmt.Errorf("save keystore: %w", err)
		}

		fmt.Printf("✓ New wallet created\n")
		fmt.Printf("  Address: %s\n", crypto.AddressToHex(w.Address))
		fmt.Printf("  Keystore: %s\n", ksPath)
		fmt.Println()
		fmt.Println("⚠ Back up your keystore file and remember your password.")
		fmt.Println("   There is NO recovery mechanism — lost keys = lost funds.")
		return nil
	},
}

var walletShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Display the address stored in the keystore file",
	RunE: func(_ *cobra.Command, _ []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if flagDataDir != "" {
			cfg.Node.DataDir = flagDataDir
		}
		ksPath := resolvePath(cfg.Node.DataDir, cfg.Node.KeystoreFile)
		addr, err := keystore.PeekAddress(ksPath)
		if err != nil {
			return fmt.Errorf("read keystore %s: %w", ksPath, err)
		}
		fmt.Printf("Address: %s\n", addr)
		fmt.Printf("Keystore: %s\n", ksPath)
		return nil
	},
}

var (
	flagShieldAmount    uint64
	flagShieldZAddr     string
	flagUnshieldTo      string
	flagUnshieldNull    string
	flagShieldNonce     uint64
)

var walletShieldCmd = &cobra.Command{
	Use:   "shield",
	Short: "Deposit transparent ONXC into the shielded pool",
	RunE: func(cmd *cobra.Command, _ []string) error {
		if flagShieldAmount == 0 {
			return fmt.Errorf("--amount must be > 0 (in nano-ONXC)")
		}
		w, err := unlockKeystore()
		if err != nil {
			return err
		}
		defer w.Zeroize()

		recipientPK, _, err := shielded.DeriveKEMKeypair(w.PrivateKey)
		if err != nil {
			return fmt.Errorf("derive ML-KEM-768 shielded key: %w", err)
		}
		if flagShieldZAddr != "" {
			decoded, err := hex.DecodeString(strings.TrimPrefix(flagShieldZAddr, "0x"))
			if err != nil || len(decoded) == 0 {
				return fmt.Errorf("invalid --zaddr ML-KEM-768 public key hex")
			}
			recipientPK = decoded
		}

		note, err := shielded.NewNote(w.PublicKey, flagShieldAmount, nil)
		if err != nil {
			return fmt.Errorf("create shielded note: %w", err)
		}
		encNote, err := note.Encrypt(recipientPK)
		if err != nil {
			return fmt.Errorf("encrypt shielded note with ML-KEM-768: %w", err)
		}

		nonce := resolveTxNonce(cmd, "nonce", flagShieldNonce, w.Address)
		baseFee := resolveTxBaseFee()

		tx := core.NewShield(w.Address, w.PublicKey, nonce, flagShieldAmount, baseFee, note.Commitment(), encNote)
		txHash, err := signAndBroadcastTx(w, tx)
		if err != nil {
			return err
		}

		cm := note.Commitment()
		fmt.Printf("✓ Shield transaction broadcast\n")
		fmt.Printf("  Hash       : %s\n", txHash)
		fmt.Printf("  Commitment : 0x%x\n", cm)
		fmt.Printf("  Rho        : 0x%x\n", note.Rho)
		fmt.Printf("  Amt        : %d nano-ONXC (%g ONXC)\n", flagShieldAmount, float64(flagShieldAmount)/float64(core.OneONXC))
		return nil
	},
}

var walletUnshieldCmd = &cobra.Command{
	Use:   "unshield",
	Short: "Withdraw shielded ONXC into a transparent address",
	RunE: func(cmd *cobra.Command, _ []string) error {
		if flagShieldAmount == 0 {
			return fmt.Errorf("--amount must be > 0 (in nano-ONXC)")
		}
		if flagUnshieldTo == "" {
			return fmt.Errorf("--to address required")
		}
		toAddr, err := crypto.HexToAddress(flagUnshieldTo)
		if err != nil {
			return fmt.Errorf("invalid --to address: %w", err)
		}

		w, err := unlockKeystore()
		if err != nil {
			return err
		}
		defer w.Zeroize()

		var nf [crypto.HashSize]byte
		if flagUnshieldNull != "" {
			decoded, err := hex.DecodeString(strings.TrimPrefix(flagUnshieldNull, "0x"))
			if err != nil || len(decoded) != crypto.HashSize {
				return fmt.Errorf("--nullifier must be a 32-byte hex string")
			}
			copy(nf[:], decoded)
		} else {
			var rho [crypto.HashSize]byte
			if _, err := rand.Read(rho[:]); err != nil {
				return fmt.Errorf("generate unshield entropy: %w", err)
			}
			cm := crypto.Hash256(append([]byte("OENEXA_UNSHIELD"), toAddr[:]...))
			nf = shielded.ComputeNullifier(w.PrivateKey, rho, cm)
		}

		nonce := resolveTxNonce(cmd, "nonce", flagShieldNonce, w.Address)
		baseFee := resolveTxBaseFee()

		tx := core.NewUnshield(toAddr, w.PublicKey, nonce, flagShieldAmount, baseFee, nf, nil)
		txHash, err := signAndBroadcastTx(w, tx)
		if err != nil {
			return err
		}

		fmt.Printf("✓ Unshield transaction broadcast\n")
		fmt.Printf("  Hash      : %s\n", txHash)
		fmt.Printf("  To        : %s\n", flagUnshieldTo)
		fmt.Printf("  Nullifier : 0x%x\n", nf)
		fmt.Printf("  Amt       : %d nano-ONXC (%g ONXC)\n", flagShieldAmount, float64(flagShieldAmount)/float64(core.OneONXC))
		return nil
	},
}

var walletExportVKCmd = &cobra.Command{
	Use:   "export-viewing-key",
	Short: "Export the viewing key for selective regulatory disclosure",
	RunE: func(_ *cobra.Command, _ []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if flagDataDir != "" {
			cfg.Node.DataDir = flagDataDir
		}
		password := resolvePassword()
		if password == "" {
			return fmt.Errorf("password required (--password or ONXC_PASSWORD env var)")
		}
		ksPath := resolvePath(cfg.Node.DataDir, cfg.Node.KeystoreFile)
		w, err := keystore.Decrypt(ksPath, password)
		if err != nil {
			return fmt.Errorf("unlock wallet: %w", err)
		}
		defer w.Zeroize()
		vk := crypto.Hash256(append([]byte("OENEXA_VIEWING_KEY"), w.PrivateKey...))
		fmt.Printf("Viewing Key: %s\n", hex.EncodeToString(vk[:]))
		return nil
	},
}

var walletKemPubCmd = &cobra.Command{
	Use:   "kem-pubkey",
	Short: "Print your deterministic ML-KEM-768 receiving public key for shielded notes",
	RunE: func(_ *cobra.Command, _ []string) error {
		w, err := unlockKeystore()
		if err != nil {
			return err
		}
		defer w.Zeroize()
		pubKEM, _, err := shielded.DeriveKEMKeypair(w.PrivateKey)
		if err != nil {
			return err
		}
		fmt.Printf("ML-KEM-768 Public Key: 0x%s\n", hex.EncodeToString(pubKEM))
		return nil
	},
}

func init() {
	walletShieldCmd.Flags().Uint64Var(&flagShieldAmount, "amount", 0, "amount in nano-ONXC")
	walletShieldCmd.Flags().StringVar(&flagShieldZAddr, "zaddr", "", "recipient ML-KEM-768 shielded public key (hex; defaults to derived local wallet KEM key)")
	walletShieldCmd.Flags().Uint64Var(&flagShieldNonce, "nonce", 0, "sender nonce (auto-fetched if omitted)")

	walletUnshieldCmd.Flags().Uint64Var(&flagShieldAmount, "amount", 0, "amount in nano-ONXC")
	walletUnshieldCmd.Flags().StringVar(&flagUnshieldTo, "to", "", "recipient transparent address (hex)")
	walletUnshieldCmd.Flags().StringVar(&flagUnshieldNull, "nullifier", "", "note nullifier (32-byte hex; derived if omitted)")
	walletUnshieldCmd.Flags().Uint64Var(&flagShieldNonce, "nonce", 0, "sender nonce (auto-fetched if omitted)")

	walletCmd.AddCommand(walletNewCmd)
	walletCmd.AddCommand(walletShowCmd)
	walletCmd.AddCommand(walletShieldCmd)
	walletCmd.AddCommand(walletUnshieldCmd)
	walletCmd.AddCommand(walletExportVKCmd)
	walletCmd.AddCommand(walletKemPubCmd)
}

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node db (offline backup, restore, verify, reindex)
// ─────────────────────────────────────────────────────────────────────────────

var (
	flagDBBackupOut  string
	flagDBBackupFrom string
)

func resolveDBConfig(dataDirOverride string) (*config.Config, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	if dataDirOverride != "" {
		cfg.Node.DataDir = dataDirOverride
	} else if flagDataDir != "" {
		cfg.Node.DataDir = flagDataDir
	}
	return cfg, nil
}

func runDBBackup(dataDir, outDir string) error {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return err
	}
	return node.BackupNodeData(cfg, outDir)
}

func runDBRestore(dataDir, srcDir string) error {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return err
	}
	return node.RestoreNodeData(srcDir, cfg)
}

func runDBVerify(dataDir string) error {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return err
	}
	return node.VerifyNodeData(cfg)
}

func runDBReindex(dataDir string) (uint64, error) {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return 0, err
	}
	return node.ReindexNodeData(cfg)
}

var dbCmd = &cobra.Command{
	Use:   "db",
	Short: "Offline database backup, restore, integrity verification, and reindex",
}

var dbBackupCmd = &cobra.Command{
	Use:   "backup",
	Short: "Create checksummed point-in-time backups of blocks and state DBs",
	RunE: func(_ *cobra.Command, _ []string) error {
		if strings.TrimSpace(flagDBBackupOut) == "" {
			return fmt.Errorf("--out directory is required")
		}
		if err := runDBBackup("", flagDBBackupOut); err != nil {
			return err
		}
		fmt.Printf("✓ Database backup written to %s\n", flagDBBackupOut)
		return nil
	},
}

var dbRestoreCmd = &cobra.Command{
	Use:   "restore",
	Short: "Verify checksums and restore blocks and state DBs from a backup",
	RunE: func(_ *cobra.Command, _ []string) error {
		if strings.TrimSpace(flagDBBackupFrom) == "" {
			return fmt.Errorf("--from directory is required")
		}
		if err := runDBRestore("", flagDBBackupFrom); err != nil {
			return err
		}
		fmt.Printf("✓ Database restored cleanly from %s\n", flagDBBackupFrom)
		return nil
	},
}

var dbVerifyCmd = &cobra.Command{
	Use:   "verify",
	Short: "Verify stored block hashes, chain linkage, and tip state root",
	RunE: func(_ *cobra.Command, _ []string) error {
		if err := runDBVerify(""); err != nil {
			return err
		}
		fmt.Println("✓ Chain & state database integrity verified")
		return nil
	},
}

var dbReindexCmd = &cobra.Command{
	Use:   "reindex",
	Short: "Migrate schema and rebuild height/tx/receipt indexes",
	RunE: func(_ *cobra.Command, _ []string) error {
		tipH, err := runDBReindex("")
		if err != nil {
			return err
		}
		fmt.Printf("✓ Reindexed storage up to height %d\n", tipH)
		return nil
	},
}

func init() {
	dbBackupCmd.Flags().StringVar(&flagDBBackupOut, "out", "", "destination directory for checksummed DB backups")
	dbRestoreCmd.Flags().StringVar(&flagDBBackupFrom, "from", "", "source backup directory")
	dbCmd.AddCommand(dbBackupCmd)
	dbCmd.AddCommand(dbRestoreCmd)
	dbCmd.AddCommand(dbVerifyCmd)
	dbCmd.AddCommand(dbReindexCmd)
}

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node tx send
// ─────────────────────────────────────────────────────────────────────────────

var txCmd = &cobra.Command{
	Use:   "tx",
	Short: "Transaction commands",
}

var (
	flagTxTo     string
	flagTxAmount uint64
	flagTxNonce  uint64
)

var txSendCmd = &cobra.Command{
	Use:   "send",
	Short: "Sign and broadcast an ONXC transfer",
	RunE: func(cmd *cobra.Command, _ []string) error {
		if flagTxTo == "" {
			return fmt.Errorf("--to address required")
		}
		if flagTxAmount == 0 {
			return fmt.Errorf("--amount must be > 0 (in nano-ONXC)")
		}

		toAddr, err := crypto.HexToAddress(flagTxTo)
		if err != nil {
			return fmt.Errorf("invalid --to address: %w", err)
		}

		w, err := unlockKeystore()
		if err != nil {
			return err
		}
		defer w.Zeroize()

		nonce := resolveTxNonce(cmd, "nonce", flagTxNonce, w.Address)
		baseFee := resolveTxBaseFee()

		tx := core.NewTransfer(w.Address, toAddr, w.PublicKey, nonce, flagTxAmount, baseFee)
		txHash, err := signAndBroadcastTx(w, tx)
		if err != nil {
			return err
		}

		fmt.Printf("✓ Transaction broadcast\n")
		fmt.Printf("  Hash : %s\n", txHash)
		fmt.Printf("  From : %s\n", crypto.AddressToHex(w.Address))
		fmt.Printf("  To   : %s\n", flagTxTo)
		fmt.Printf("  Amt  : %d nano-ONXC (%g ONXC)\n", flagTxAmount, float64(flagTxAmount)/float64(core.OneONXC))
		return nil
	},
}

func init() {
	txSendCmd.Flags().StringVar(&flagTxTo, "to", "", "destination address (hex)")
	txSendCmd.Flags().Uint64Var(&flagTxAmount, "amount", 0, "amount in nano-ONXC (1 ONXC = 1 000 000 000 nano-ONXC)")
	txSendCmd.Flags().Uint64Var(&flagTxNonce, "nonce", 0, "sender nonce (use oenexa-node query nonce to get the current value)")
	txCmd.AddCommand(txSendCmd)
}

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node query
// ─────────────────────────────────────────────────────────────────────────────

var queryCmd = &cobra.Command{
	Use:   "query",
	Short: "Query chain state via RPC",
}

var queryBalanceCmd = &cobra.Command{
	Use:   "balance",
	Short: "Query the balance of an address",
	RunE: func(_ *cobra.Command, args []string) error {
		addr := flagQueryAddr
		if addr == "" && len(args) > 0 {
			addr = args[0]
		}
		if addr == "" {
			return fmt.Errorf("address required (--address or positional arg)")
		}
		result, err := rpcCall(flagRPCAddr, "onxc_getBalance", []string{addr})
		if err != nil {
			return err
		}
		balNano := extractUint64(result, "balance_nano_onxc")
		fmt.Printf("Address : %s\n", addr)
		fmt.Printf("Balance : %d nano-ONXC  (%g ONXC)\n", balNano, float64(balNano)/float64(core.OneONXC))
		return nil
	},
}

var queryChainCmd = &cobra.Command{
	Use:   "chain",
	Short: "Display current chain status",
	RunE: func(_ *cobra.Command, _ []string) error {
		result, err := rpcCall(flagRPCAddr, "onxc_chainInfo", nil)
		if err != nil {
			return err
		}
		printMap(result)
		return nil
	},
}

var queryBlockCmd = &cobra.Command{
	Use:   "block",
	Short: "Display a block by height",
	RunE: func(cmd *cobra.Command, _ []string) error {
		if flagQueryHeight == 0 && !cmd.Flags().Changed("height") {
			return fmt.Errorf("--height required")
		}
		result, err := rpcCall(flagRPCAddr, "onxc_blockByHeight", []uint64{flagQueryHeight})
		if err != nil {
			return err
		}
		printMap(result)
		return nil
	},
}

var queryFeeCmd = &cobra.Command{
	Use:   "fee",
	Short: "Display current fee estimate for all tiers",
	RunE: func(_ *cobra.Command, _ []string) error {
		result, err := rpcCall(flagRPCAddr, "onxc_feeEstimate", nil)
		if err != nil {
			return err
		}
		printMap(result)
		return nil
	},
}

var (
	flagQueryAddr   string
	flagQueryHeight uint64
)

var queryTurnstileCmd = &cobra.Command{
	Use:   "turnstile",
	Short: "Display current turnstile supply conservation status",
	RunE: func(_ *cobra.Command, _ []string) error {
		result, err := rpcCall(flagRPCAddr, "onxc_getTurnstileStatus", nil)
		if err != nil {
			return err
		}
		printMap(result)
		return nil
	},
}

func init() {
	queryBalanceCmd.Flags().StringVar(&flagQueryAddr, "address", "", "address to query")
	queryBlockCmd.Flags().Uint64Var(&flagQueryHeight, "height", 0, "block height to retrieve")

	queryCmd.AddCommand(queryBalanceCmd)
	queryCmd.AddCommand(queryChainCmd)
	queryCmd.AddCommand(queryBlockCmd)
	queryCmd.AddCommand(queryFeeCmd)
	queryCmd.AddCommand(queryTurnstileCmd)
}

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node version
// ─────────────────────────────────────────────────────────────────────────────

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the node version",
	Run: func(_ *cobra.Command, _ []string) {
		fmt.Printf("oenexa-node %s\n", upgrade.Current())
		fmt.Println("Chain ID: 1  (OENEXA Mainnet)")
		fmt.Println("Ticker  : ONXC  (Open Network for the Next Generation Coin)")
		fmt.Println("Crypto  : ML-DSA-65 (FIPS 204) | ML-KEM-768 (FIPS 203) | SHA-3-256 (FIPS 202)")
		fmt.Println("Privacy : Dual-Pool Quantum Shielded Engine (Transparent + Shielded)")
	},
}

// ─────────────────────────────────────────────────────────────────────────────
// Entry point
// ─────────────────────────────────────────────────────────────────────────────

func main() {
	// Silence the default log timestamp prefix, so our package-level prefixes
	// are the sole source of context.
	log.SetFlags(log.Ltime | log.Lmicroseconds)

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Helpers
// ─────────────────────────────────────────────────────────────────────────────

func loadConfig() (*config.Config, error) {
	var cfg *config.Config
	var err error
	if flagConfig != "" {
		cfg, err = config.Load(flagConfig)
	} else if flagTestnet {
		cfg = config.TestnetDefault()
	} else {
		cfg = config.Default()
	}
	if err != nil {
		return nil, err
	}
	if flagDataDir != "" {
		cfg.Node.DataDir = flagDataDir
	}
	if flagKeystore != "" {
		cfg.Node.KeystoreFile = flagKeystore
	}
	return cfg, nil
}

func resolvePassword() string {
	if flagPassword != "" {
		return flagPassword
	}
	return os.Getenv("ONXC_PASSWORD")
}

func resolvePath(dataDir, rel string) string {
	if rel == "" || strings.HasPrefix(rel, "/") || filepath.IsAbs(rel) {
		return rel
	}
	if strings.HasPrefix(dataDir, "~/") {
		home, _ := os.UserHomeDir()
		dataDir = filepath.Join(home, dataDir[2:])
	}
	return filepath.ToSlash(filepath.Join(dataDir, rel))
}

func unlockKeystore() (*crypto.Wallet, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	if flagDataDir != "" {
		cfg.Node.DataDir = flagDataDir
	}
	password := resolvePassword()
	if password == "" {
		return nil, fmt.Errorf("password required (--password or ONXC_PASSWORD env var)")
	}
	ksPath := resolvePath(cfg.Node.DataDir, cfg.Node.KeystoreFile)
	w, err := keystore.Decrypt(ksPath, password)
	if err != nil {
		return nil, fmt.Errorf("unlock wallet: %w", err)
	}
	return w, nil
}

func resolveTxNonce(cmd *cobra.Command, flagName string, explicit uint64, addr [crypto.AddressSize]byte) uint64 {
	if cmd != nil && cmd.Flags().Changed(flagName) {
		return explicit
	}
	result, err := rpcCall(flagRPCAddr, "onxc_getTransactionCount", []string{crypto.AddressToHex(addr)})
	if err != nil {
		return explicit
	}
	return extractUint64(result, "nonce")
}

func resolveTxBaseFee() uint64 {
	baseFee, err := fetchBaseFee(flagRPCAddr)
	if err != nil || baseFee == 0 {
		if err != nil {
			log.Printf("[warn] could not fetch base fee: %v — using InitialBaseFee=%d", err, core.InitialBaseFee)
		}
		return core.InitialBaseFee
	}
	return baseFee
}

func signAndBroadcastTx(w *crypto.Wallet, tx *core.Transaction) (string, error) {
	if err := tx.Sign(w.PrivateKey); err != nil {
		return "", fmt.Errorf("sign tx: %w", err)
	}
	raw, err := gobEncodeTx(tx)
	if err != nil {
		return "", fmt.Errorf("encode tx: %w", err)
	}
	result, err := rpcCall(flagRPCAddr, "onxc_sendRawTransaction", []string{hex.EncodeToString(raw)})
	if err != nil {
		return "", fmt.Errorf("broadcast: %w", err)
	}
	return extractString(result, "tx_hash"), nil
}

func printBanner() {
	fmt.Println("╔══════════════════════════════════════════════════════════════════╗")
	fmt.Printf("║  OENEXA (ONXC) %-50s║\n", upgrade.Current())
	fmt.Println("║  ML-DSA-65 / ML-KEM-768 / SHA-3-256 | EIP-1559 Ultra-Low Fees    ║")
	fmt.Println("╚══════════════════════════════════════════════════════════════════╝")
}

// ─────────────────────────────────────────────────────────────────────────────
// JSON-RPC client helpers (used by query and tx commands)
// ─────────────────────────────────────────────────────────────────────────────

type rpcReq struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      int         `json:"id"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// rpcCall sends a JSON-RPC 2.0 request and returns the decoded Result.
func rpcCall(endpoint, method string, params interface{}) (map[string]interface{}, error) {
	u, err := url.ParseRequestURI(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid RPC endpoint %q", endpoint)
	}
	body, err := json.Marshal(rpcReq{
		JSONRPC: "2.0",
		ID:      1,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequest(http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	token := flagRPCToken
	if token == "" {
		token = os.Getenv("ONXC_RPC_TOKEN")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	// #nosec G107 -- CLI operator-specified RPC endpoint validated for http/https scheme
	httpResp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", endpoint, err)
	}
	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			fmt.Printf("WARN: could not close HTTP response body: %v\n", err)
		}
	}(httpResp.Body)

	data, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if httpResp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d from %s: %s", httpResp.StatusCode, endpoint, strings.TrimSpace(string(data)))
	}

	var resp rpcResp
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("RPC error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	var result map[string]interface{}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		// Might be a scalar (e.g. onxc_blockHeight returns uint64).
		return map[string]interface{}{"value": string(resp.Result)}, nil
	}
	return result, nil
}

func fetchBaseFee(endpoint string) (uint64, error) {
	result, err := rpcCall(endpoint, "onxc_gasPrice", nil)
	if err != nil {
		return 0, err
	}
	return extractUint64(result, "base_fee"), nil
}

func extractString(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func extractUint64(m map[string]interface{}, key string) uint64 {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return uint64(n)
		case uint64:
			return n
		}
	}
	return 0
}

func printMap(m map[string]interface{}) {
	for k, v := range m {
		fmt.Printf("  %-25s: %v\n", k, v)
	}
}

func gobEncodeTx(tx *core.Transaction) ([]byte, error) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(tx); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Ensure time is used (it's transitively used in loadConfig / node).
var _ = time.Second

// Ensure json is used for string parsing.
var _ = strings.TrimSpace
