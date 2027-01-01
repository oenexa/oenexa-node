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
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/node"
	"github.com/oenexa/oenexa/internal/upgrade"
)

// ─────────────────────────────────────────────────────────────────────────────
// Root command
// ─────────────────────────────────────────────────────────────────────────────

var rootCmd = &cobra.Command{
	Use:     "oenexa-node",
	Aliases: []string{"oenexa-node"},
	Short:   "ONX Chain (ONXC) node software (`oenexa-node`) by OENEXA — post-quantum Layer-1 blockchain",
	Long: `ONX Chain (Native Coin: ONXC — Open Network for the Next Generation Coin).
Node software: oenexa-node | Protocol: ONX Protocol | Network: ONX Network | Ecosystem: OENEXA.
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
	rootCmd.AddCommand(zkCmd)
	rootCmd.AddCommand(releaseCmd)
	rootCmd.AddCommand(newGenesisCommand())
	rootCmd.AddCommand(configCmd)
	rootCmd.AddCommand(versionCmd)
}

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node start
// ─────────────────────────────────────────────────────────────────────────────

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start the full node",
	Long: `Start an ONX Chain full node on ONX Network.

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

func runStart(cmd *cobra.Command, _ []string) error {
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
	}
	if cmd != nil && cmd.Flags().Changed("metrics-addr") && flagMetricAddr != "" {
		cfg.Metrics.ListenAddr = flagMetricAddr
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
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

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node db (offline backup, restore, verify, reindex)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node tx send
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node query
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// oenexa-node version
// ─────────────────────────────────────────────────────────────────────────────

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Validate node configuration files",
}

var configValidateCmd = &cobra.Command{
	Use:   "validate",
	Short: "Parse and validate a TOML configuration file for mainnet/testnet readiness",
	RunE: func(_ *cobra.Command, _ []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if err := cfg.Validate(); err != nil {
			return err
		}
		fmt.Printf("config OK (network_id=%d name=%q bootstrap_peers=%d zk_enabled=%v)\n",
			cfg.Chain.NetworkID, cfg.Chain.Name, len(cfg.P2P.BootstrapPeers), cfg.ZK.Enabled)
		return nil
	},
}

func init() {
	configCmd.AddCommand(configValidateCmd)
}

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
	switch {
	case flagConfig != "":
		cfg, err = config.Load(flagConfig)
	case flagTestnet:
		cfg = config.TestnetDefault()
	default:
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
		return nil, errors.New("password required (--password or ONXC_PASSWORD env var)")
	}
	ksPath := resolvePath(cfg.Node.DataDir, cfg.Node.KeystoreFile)
	w, err := keystore.Decrypt(ksPath, password)
	if err != nil {
		return nil, fmt.Errorf("unlock wallet: %w", err)
	}
	return w, nil
}

func printBanner() {
	fmt.Println("╔══════════════════════════════════════════════════════════════════╗")
	fmt.Printf("║  OENEXA (ONXC) %-50s║\n", upgrade.Current())
	fmt.Println("║  ML-DSA-65 / ML-KEM-768 / SHA-3-256 | EIP-1559 Ultra-Low Fees    ║")
	fmt.Println("╚══════════════════════════════════════════════════════════════════╝")
}
