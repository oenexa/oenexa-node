package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/shielded"
)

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
			return errors.New("password required (--password or ONXC_PASSWORD env var)")
		}

		ksPath := resolvePath(cfg.Node.DataDir, cfg.Node.KeystoreFile)
		if _, statErr := os.Stat(ksPath); statErr == nil {
			return fmt.Errorf("keystore already exists at %s — delete it first if you want a new wallet", ksPath)
		}

		w, err := crypto.NewWallet()
		if err != nil {
			return fmt.Errorf("generate wallet: %w", err)
		}
		defer w.Zeroize()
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
	flagWalletZKDir     string
	flagWalletZKSHA3    string
	flagShieldRho       string
	flagShieldRcm       string
	flagShieldLeafIndex uint32
	flagShieldRecvOwner string
)

var walletShieldCmd = &cobra.Command{
	Use:   "shield",
	Short: "Deposit transparent ONXC into the shielded pool",
	RunE: func(cmd *cobra.Command, _ []string) error {
		if flagShieldAmount == 0 {
			return errors.New("--amount must be > 0 (in nano-ONXC)")
		}
		w, err := unlockKeystore()
		if err != nil {
			return err
		}
		defer w.Zeroize()

		if flagWalletZKDir != "" {
			return executeZKShield(cmd, w)
		}

		recipientPK, _, err := shielded.DeriveKEMKeypair(w.PrivateKey)
		if err != nil {
			return fmt.Errorf("derive ML-KEM-768 shielded key: %w", err)
		}
		if flagShieldZAddr != "" {
			decoded, err := hex.DecodeString(strings.TrimPrefix(flagShieldZAddr, "0x"))
			if err != nil || len(decoded) == 0 {
				return errors.New("invalid --zaddr ML-KEM-768 public key hex")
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

		nonce := resolveTxNonce(cmd, flagShieldNonce, w.Address)
		baseFee := resolveTxBaseFee()

		tx := core.NewShield(w.Address, w.PublicKey, nonce, flagShieldAmount, baseFee, note.Commitment(), encNote)
		tx.ChainID = resolveActiveChainID()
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
			return errors.New("--amount must be > 0 (in nano-ONXC)")
		}
		if flagUnshieldTo == "" {
			return errors.New("--to address required")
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

		if flagWalletZKDir != "" {
			return executeZKUnshield(cmd, w, toAddr)
		}

		var nf [crypto.HashSize]byte
		if flagUnshieldNull != "" {
			decoded, err := hex.DecodeString(strings.TrimPrefix(flagUnshieldNull, "0x"))
			if err != nil || len(decoded) != crypto.HashSize {
				return errors.New("--nullifier must be a 32-byte hex string")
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

		nonce := resolveTxNonce(cmd, flagShieldNonce, w.Address)
		baseFee := resolveTxBaseFee()

		tx := core.NewUnshield(toAddr, w.PublicKey, nonce, flagShieldAmount, baseFee, nf, nil)
		tx.ChainID = resolveActiveChainID()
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
			return errors.New("password required (--password or ONXC_PASSWORD env var)")
		}
		ksPath := resolvePath(cfg.Node.DataDir, cfg.Node.KeystoreFile)
		w, err := keystore.Decrypt(ksPath, password)
		if err != nil {
			return fmt.Errorf("unlock wallet: %w", err)
		}
		defer w.Zeroize()
		vkInput := append([]byte("OENEXA_VIEWING_KEY"), w.PrivateKey...)
		defer clear(vkInput)
		vk := crypto.Hash256(vkInput)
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

var walletShieldedTransferCmd = &cobra.Command{
	Use:   "shielded-transfer",
	Short: "Transfer a shielded note privately using a Groth16 ZK proof",
	RunE: func(cmd *cobra.Command, _ []string) error {
		w, err := unlockKeystore()
		if err != nil {
			return err
		}
		defer w.Zeroize()
		return executeZKShieldedTransfer(cmd, w)
	},
}

func init() {
	walletShieldCmd.Flags().Uint64Var(&flagShieldAmount, "amount", 0, "amount in nano-ONXC")
	walletShieldCmd.Flags().StringVar(&flagShieldZAddr, "zaddr", "", "recipient ML-KEM-768 shielded public key (hex; defaults to derived local wallet KEM key)")
	walletShieldCmd.Flags().Uint64Var(&flagShieldNonce, "nonce", 0, "sender nonce (auto-fetched if omitted)")
	walletShieldCmd.Flags().StringVar(&flagWalletZKDir, "zk-dir", "", "optional Groth16 proving/verifying key directory for ONXZK1 proofs")
	walletShieldCmd.Flags().StringVar(&flagWalletZKSHA3, "zk-sha3", "", "optional SHA-3-256 fingerprint pin for --zk-dir")
	walletShieldCmd.Flags().StringVar(&flagShieldRho, "rho", "", "optional 32-byte canonical scalar hex trapdoor")
	walletShieldCmd.Flags().StringVar(&flagShieldRcm, "rcm", "", "optional 32-byte canonical scalar hex commitment trapdoor")

	walletUnshieldCmd.Flags().Uint64Var(&flagShieldAmount, "amount", 0, "amount in nano-ONXC")
	walletUnshieldCmd.Flags().StringVar(&flagUnshieldTo, "to", "", "recipient transparent address (hex)")
	walletUnshieldCmd.Flags().StringVar(&flagUnshieldNull, "nullifier", "", "note nullifier (32-byte hex; derived if omitted)")
	walletUnshieldCmd.Flags().Uint64Var(&flagShieldNonce, "nonce", 0, "sender nonce (auto-fetched if omitted)")
	walletUnshieldCmd.Flags().StringVar(&flagWalletZKDir, "zk-dir", "", "Groth16 proving/verifying key directory for ONXZK1 unshield proof")
	walletUnshieldCmd.Flags().StringVar(&flagWalletZKSHA3, "zk-sha3", "", "optional SHA-3-256 fingerprint pin for --zk-dir")
	walletUnshieldCmd.Flags().StringVar(&flagShieldRho, "rho", "", "32-byte canonical scalar hex rho from note creation")
	walletUnshieldCmd.Flags().StringVar(&flagShieldRcm, "rcm", "", "32-byte canonical scalar hex rcm from note creation")
	walletUnshieldCmd.Flags().Uint32Var(&flagShieldLeafIndex, "leaf-index", 0, "commitment tree leaf index (auto-resolved via RPC if omitted)")

	walletShieldedTransferCmd.Flags().Uint64Var(&flagShieldAmount, "amount", 0, "note amount in nano-ONXC")
	walletShieldedTransferCmd.Flags().Uint64Var(&flagShieldNonce, "nonce", 0, "sender nonce (auto-fetched if omitted)")
	walletShieldedTransferCmd.Flags().StringVar(&flagWalletZKDir, "zk-dir", "", "Groth16 proving/verifying key directory")
	walletShieldedTransferCmd.Flags().StringVar(&flagWalletZKSHA3, "zk-sha3", "", "optional SHA-3-256 fingerprint pin for --zk-dir")
	walletShieldedTransferCmd.Flags().StringVar(&flagShieldRho, "rho", "", "32-byte canonical scalar hex rho of spent note")
	walletShieldedTransferCmd.Flags().StringVar(&flagShieldRcm, "rcm", "", "32-byte canonical scalar hex rcm of spent note")
	walletShieldedTransferCmd.Flags().Uint32Var(&flagShieldLeafIndex, "leaf-index", 0, "spent note leaf index (auto-resolved via RPC if omitted)")
	walletShieldedTransferCmd.Flags().StringVar(&flagShieldRecvOwner, "recipient-owner", "", "recipient BN254 MiMC owner scalar hex (defaults to self)")

	walletCmd.AddCommand(walletNewCmd)
	walletCmd.AddCommand(walletShowCmd)
	walletCmd.AddCommand(walletShieldCmd)
	walletCmd.AddCommand(walletUnshieldCmd)
	walletCmd.AddCommand(walletShieldedTransferCmd)
	walletCmd.AddCommand(walletExportVKCmd)
	walletCmd.AddCommand(walletKemPubCmd)
}
