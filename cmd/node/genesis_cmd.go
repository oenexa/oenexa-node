package main

import (
	"fmt"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/genesis"
	"github.com/spf13/cobra"
)

func newGenesisCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "genesis", Short: "Prepare and verify the ONXC mainnet ceremony"}
	cmd.AddCommand(
		&cobra.Command{Use: "proofs", Short: "Export verified reserve inclusion proofs as JSON", Args: cobra.NoArgs, RunE: exportGenesisProofs},
		&cobra.Command{Use: "prepare INPUT OUTPUT", Short: "Create a canonical public manifest from a JSON draft", Args: cobra.ExactArgs(2), RunE: prepareGenesis},
		&cobra.Command{Use: "sign", Short: "Write one detached approval using a pinned offline signer", Args: cobra.NoArgs, RunE: signGenesis},
		&cobra.Command{Use: "verify", Short: "Verify every pinned genesis approval without opening node storage", Args: cobra.NoArgs, RunE: verifyGenesis},
	)
	return cmd
}

func prepareGenesis(cmd *cobra.Command, args []string) error {
	data, err := genesis.PrepareFile(args[0])
	if err != nil {
		return err
	}
	if err = genesis.WriteArtifact(args[1], data); err != nil {
		return err
	}
	cmd.Printf("genesis_digest=%s\n", crypto.ToHex(crypto.Hash256(data)))
	return nil
}

func signGenesis(cmd *cobra.Command, _ []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	w, err := unlockKeystore()
	if err != nil {
		return err
	}
	defer w.Zeroize()
	if err = genesis.Sign(cfg.Chain, w); err != nil {
		return err
	}
	cmd.Printf("genesis_digest=%s signer=%s\n", cfg.Chain.GenesisDigest, crypto.ToHex(w.Address))
	return nil
}

func verifyGenesis(cmd *cobra.Command, _ []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	a, err := genesis.Verify(cfg.Chain)
	if err != nil {
		return err
	}
	block := a.Config.Build()
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "genesis_digest=%s genesis_hash=%s state_root=%s validators=%d signatures=%d\n", crypto.ToHex(a.Digest), crypto.ToHex(block.Hash), crypto.ToHex(block.Header.StateRoot), len(a.Config.Validators), len(cfg.Chain.GenesisSigners))
	return err
}
