package node

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/genesis"
)

func TestUnsignedMainnet(t *testing.T) {
	t.Run("Given no manifest, When booting network one, Then reject before creating data", func(t *testing.T) {
		// Given
		cfg := config.Default()
		cfg.Node.DataDir = filepath.Join(t.TempDir(), "untouched")
		// When
		n, err := New(cfg, "")
		// Then
		if n != nil {
			n.shutdown()
		}
		if err == nil {
			t.Fatal("unsigned local-wallet genesis accepted")
		}
		if _, err = os.Stat(cfg.Node.DataDir); !os.IsNotExist(err) {
			t.Fatal("wrote unsigned chain data")
		}
	})
}

func genesisWallet(t *testing.T) *crypto.Wallet {
	t.Helper()
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Zeroize)
	return w
}

func ceremonyInput(t *testing.T) genesis.Input {
	t.Helper()
	in := genesis.Input{TimestampNS: 1735689600000000000, Treasury: crypto.ToHex(genesisWallet(t).Address), Liquidity: crypto.ToHex(genesisWallet(t).Address), Staking: crypto.ToHex(genesisWallet(t).Address)}
	for range 4 {
		w := genesisWallet(t)
		in.Validators = append(in.Validators, genesis.Validator{Address: crypto.ToHex(w.Address), PublicKey: hex.EncodeToString(w.PublicKey), Power: 1})
	}
	return in
}

func approveGenesis(t *testing.T, in genesis.Input, keys ...*crypto.Wallet) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Node.DataDir = t.TempDir()
	cfg.RPC.Enabled = false
	cfg.Upgrade.Disabled = true
	cfg.P2P.ListenAddr = "127.0.0.1:0"
	path := filepath.Join(t.TempDir(), "genesis.json")
	raw, err := genesis.Prepare(in)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Chain.GenesisManifest = path
	cfg.Chain.GenesisDigest = crypto.ToHex(crypto.Hash256(raw))
	for _, w := range keys {
		cfg.Chain.GenesisSigners = append(cfg.Chain.GenesisSigners, hex.EncodeToString(w.PublicKey))
	}
	for _, w := range keys {
		if err = genesis.Sign(cfg.Chain, w); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func TestApprovedGenesis(t *testing.T) {
	t.Run("Given an approved roster, When independent observers boot and restart, Then roots, balances and powers agree", func(t *testing.T) {
		// Given
		in := ceremonyInput(t)
		a, b := genesisWallet(t), genesisWallet(t)
		cfg := approveGenesis(t, in, a, b)
		dir := cfg.Node.DataDir
		var first [crypto.HashSize]byte
		// When
		for i, d := range []string{dir, t.TempDir(), dir} {
			cfg.Node.DataDir = d
			n, err := New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			// Then
			blk := n.engine.BlockByHeight(0)
			if i == 0 {
				first = blk.Hash
			}
			if blk.Hash != first || blk.Header.StateRoot != n.st.PreviewRoot() {
				t.Fatal("genesis mismatch")
			}
			for addr, amount := range map[string]uint64{in.Treasury: core.TreasuryAllocation, in.Liquidity: core.LiquidityReserve, in.Staking: core.StakingBootstrap} {
				id, _ := crypto.HexToHash(addr)
				if n.st.GetBalance(id) != amount {
					t.Fatal("reserve mismatch")
				}
			}
			for _, v := range in.Validators {
				id, _ := crypto.HexToHash(v.Address)
				val := n.engine.ValidatorSet().Get(id)
				if val == nil || val.VotingPower != 1 || hex.EncodeToString(val.PublicKey) != v.PublicKey || n.st.GetBalance(id) != 0 {
					t.Fatal("validator mismatch")
				}
			}
			n.shutdown()
		}
		// Given a changed roster with the same proposer and allocations
		in.Validators[1], in.Validators[2] = in.Validators[2], in.Validators[1]
		changed := approveGenesis(t, in, a, b)
		changed.Node.DataDir = dir
		// When
		_, err := New(changed, "")
		// Then
		if err == nil {
			t.Fatal("replaced persisted validator order")
		}
	})
}

func TestMainnetBoundaries(t *testing.T) {
	for _, scenario := range []string{"digest", "signer", "duplicate", "single", "unsigned", "bad signature", "tampered", "conflicting roster", "network", "zero network", "miner", "oversized"} {
		t.Run("Given "+scenario+", When booting, Then reject before creating storage", func(t *testing.T) {
			// Given
			a, b := genesisWallet(t), genesisWallet(t)
			cfg := approveGenesis(t, ceremonyInput(t), a, b)
			c := &cfg.Chain
			sig := c.GenesisManifest + "." + crypto.ToHex(a.Address) + ".sig"
			var err error
			switch scenario {
			case "digest":
				c.GenesisDigest = crypto.ToHex(crypto.ZeroHash)
			case "signer":
				c.GenesisSigners[0] = "ff"
			case "duplicate":
				c.GenesisSigners[1] = c.GenesisSigners[0]
			case "single":
				c.GenesisSigners = c.GenesisSigners[:1]
			case "unsigned":
				err = os.Remove(sig)
			case "bad signature":
				err = os.WriteFile(sig, make([]byte, crypto.SignatureSize), 0600)
			case "tampered":
				err = os.WriteFile(c.GenesisManifest, []byte("{}"), 0600)
			case "conflicting roster":
				c.Validators = []string{"other"}
			case "zero network":
				c.NetworkID = 0
			case "network":
				c.NetworkID = 2
			case "miner":
				cfg.Node.MinerEnabled = true
			case "oversized":
				err = os.WriteFile(c.GenesisManifest, bytes.Repeat([]byte(" "), 2<<20), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			// When
			n, err := New(cfg, "")
			// Then
			if n != nil {
				n.shutdown()
			}
			if err == nil {
				t.Fatal("invalid configuration accepted")
			}
			if _, err = os.Stat(filepath.Join(cfg.Node.DataDir, cfg.Storage.BlocksDir)); !os.IsNotExist(err) {
				t.Fatal("storage created")
			}
		})
	}
}
