package main

import (
	"encoding/hex"
	"fmt"
	"log"

	"github.com/spf13/cobra"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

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
		tx.ChainID = resolveActiveChainID()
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
