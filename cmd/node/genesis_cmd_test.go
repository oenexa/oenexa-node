package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/genesis"
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/mpt"
)

func TestGenesisCommands(t *testing.T) {
	t.Run("Given independent operators, When preparing, signing and verifying, Then print matching public evidence and never overwrite approvals", func(t *testing.T) {
		// Given
		dir := t.TempDir()
		wallet := func() *crypto.Wallet {
			w, err := crypto.NewWallet()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(w.Zeroize)
			return w
		}
		a, b := wallet(), wallet()
		in := genesis.Input{TimestampNS: 1735689600000000000, Treasury: crypto.ToHex(wallet().Address), Liquidity: crypto.ToHex(wallet().Address), Staking: crypto.ToHex(wallet().Address)}
		for range 4 {
			w := wallet()
			in.Validators = append(in.Validators, genesis.Validator{Address: crypto.ToHex(w.Address), PublicKey: hex.EncodeToString(w.PublicKey), Power: 1})
		}
		draft := filepath.Join(dir, "input.json")
		out := filepath.Join(dir, "genesis.json")
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(draft, raw, 0600); err != nil {
			t.Fatal(err)
		}
		oldCfg, oldKS, oldPassword := flagConfig, flagKeystore, flagPassword
		t.Cleanup(func() { flagConfig, flagKeystore, flagPassword = oldCfg, oldKS, oldPassword })
		flagConfig = filepath.Join(dir, "node.toml")
		flagPassword = crypto.ToHex(wallet().Address)
		var buf bytes.Buffer
		run := func(args ...string) error {
			c := newGenesisCommand()
			c.SetArgs(args)
			c.SetOut(&buf)
			c.SetErr(&buf)
			return c.Execute()
		}
		// When
		if err = run("prepare", draft, out); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		digest := crypto.ToHex(crypto.Hash256(data))
		cfg := fmt.Sprintf("[chain]\nnetwork_id=1\ngenesis_manifest=%q\ngenesis_digest=%q\ngenesis_signers=[\"%x\",\"%x\"]\n", out, digest, a.PublicKey, b.PublicKey)
		if err = os.WriteFile(flagConfig, []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
		for i, w := range []*crypto.Wallet{a, b} {
			if run("verify") == nil {
				t.Fatal("accepted incomplete ceremony")
			}
			flagKeystore = filepath.Join(dir, fmt.Sprintf("test-%d.json", i))
			if err = keystore.Encrypt(flagKeystore, flagPassword, w); err != nil {
				t.Fatal(err)
			}
			if err = run("sign"); err != nil {
				t.Fatal(err)
			}
		}
		buf.Reset()
		err = run("verify")
		// Then
		if err != nil || !strings.Contains(buf.String(), digest) || !strings.Contains(buf.String(), "state_root") {
			t.Fatalf("missing public evidence: %v", err)
		}
		// Given completed approvals
		buf.Reset()
		// When
		if err = run("proofs"); err != nil {
			t.Fatal(err)
		}
		// Then
		var report struct {
			Root   string `json:"state_root"`
			Proofs map[string]struct {
				Balance uint64   `json:"balance_nano,string"`
				Path    []string `json:"siblings"`
			} `json:"reserves"`
		}
		if err = json.Unmarshal(buf.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		root, err := crypto.HexToHash(report.Root)
		if err != nil || len(report.Proofs) != 3 {
			t.Fatal("missing reserve proofs")
		}
		for addr, amount := range map[string]uint64{in.Treasury: 5_000_000_000_000_000, in.Liquidity: 3_000_000_000_000_000, in.Staking: 2_000_000_000_000_000} {
			p := report.Proofs[addr]
			id, _ := crypto.HexToHash(addr)
			var siblings [][crypto.HashSize]byte
			for _, s := range p.Path {
				h, e := crypto.HexToHash(s)
				if e != nil {
					t.Fatal(e)
				}
				siblings = append(siblings, h)
			}
			if p.Balance != amount || !mpt.VerifyProof(root, id, mpt.EncodeAccountHash(0, amount, crypto.ZeroHash, crypto.ZeroHash), siblings) {
				t.Fatal("incorrect balance proof")
			}
		}
		if run("sign") == nil || run("prepare", draft, out) == nil {
			t.Fatal("replaced existing ceremony file")
		}
	})
}

func TestGenesisInputErrors(t *testing.T) {
	t.Run("Given missing configuration or credentials, When using the ceremony CLI, Then reject without creating files", func(t *testing.T) {
		// Given
		saved, pass := flagConfig, flagPassword
		t.Cleanup(func() { flagConfig, flagPassword = saved, pass })
		flagConfig = filepath.Join(t.TempDir(), "missing.toml")
		flagPassword = ""
		t.Setenv("ONXC_PASSWORD", "")
		cmd := newGenesisCommand()
		// When
		failures := []error{prepareGenesis(cmd, []string{flagConfig, flagConfig}), signGenesis(cmd, nil), verifyGenesis(cmd, nil), exportGenesisProofs(cmd, nil)}
		flagConfig = ""
		failures = append(failures, signGenesis(cmd, nil), exportGenesisProofs(cmd, nil))
		// Then
		for _, err := range failures {
			if err == nil {
				t.Fatal("missing input accepted")
			}
		}
	})
}

func TestReserveProofMismatch(t *testing.T) {
	t.Run("Given an absent reserve or incorrect root, When creating evidence, Then fail before export", func(t *testing.T) {
		// Given
		trie := mpt.New(nil)
		addr := crypto.Hash256([]byte("reserve"))
		value := mpt.EncodeAccountHash(0, 1, crypto.ZeroHash, crypto.ZeroHash)
		// When
		a := &genesis.Approval{Config: &core.GenesisConfig{Allocations: map[[crypto.AddressSize]byte]uint64{addr: 1}}}
		var out bytes.Buffer
		missing := writeReserveProofs(&out, a, trie)
		if err := trie.Update(addr, value); err != nil {
			t.Fatal(err)
		}
		a.Config.Allocations[addr] = 2
		wrong := writeReserveProofs(&out, a, trie)
		// Then
		if missing == nil || wrong == nil || out.Len() != 0 {
			t.Fatal("invalid proof accepted")
		}
	})
}
