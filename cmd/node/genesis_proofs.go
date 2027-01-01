package main

import (
	"encoding/json"
	"errors"
	"io"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/genesis"
	"github.com/oenexa/oenexa/internal/mpt"
	"github.com/spf13/cobra"
)

type reserveProof struct {
	Balance  uint64   `json:"balance_nano,string"`
	Siblings []string `json:"siblings"`
}

// Export only the reconstructed genesis allocations. No live wallet or state
// is read. An inclusion proof does not establish control of a reserve.
func exportGenesisProofs(cmd *cobra.Command, _ []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	a, err := genesis.Verify(cfg.Chain)
	if err != nil {
		return err
	}
	return writeReserveProofs(cmd.OutOrStdout(), a, a.Config.AllocationTrie())
}

func writeReserveProofs(out io.Writer, a *genesis.Approval, trie *mpt.Trie) error {
	block := a.Config.Build()
	root := block.Header.StateRoot

	proofs := make(map[string]reserveProof)
	for addr, amount := range a.Config.Allocations {
		path, err := trie.Prove(addr)
		if err != nil {
			return err
		}
		value := mpt.EncodeAccountHash(0, amount, crypto.ZeroHash, crypto.ZeroHash)
		if !mpt.VerifyProof(root, addr, value, path) {
			return errors.New("genesis reserve proof does not match approved root")
		}
		p := reserveProof{Balance: amount}
		for _, h := range path {
			p.Siblings = append(p.Siblings, crypto.ToHex(h))
		}
		proofs[crypto.ToHex(addr)] = p
	}
	return json.NewEncoder(out).Encode(struct {
		Digest   string                  `json:"genesis_digest"`
		Hash     string                  `json:"genesis_hash"`
		Root     string                  `json:"state_root"`
		Reserves map[string]reserveProof `json:"reserves"`
	}{crypto.ToHex(a.Digest), crypto.ToHex(block.Hash), crypto.ToHex(root), proofs})
}
