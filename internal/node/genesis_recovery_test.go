package node

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/state"
)

func TestGenesisRecovery(t *testing.T) {
	for _, scenario := range []string{"lost tip", "wrong network", "lost marker", "wrong block", "wrong state", "wrong tip", "consensus override", "missing block", "extra signature"} {
		t.Run("Given "+scenario+", When reopening mainnet, Then reject inconsistent storage", func(t *testing.T) {
			// Given
			cfg := approveGenesis(t, ceremonyInput(t), genesisWallet(t), genesisWallet(t))
			n, err := New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			block := n.engine.BlockByHeight(0)
			switch scenario {
			case "lost tip":
				err = n.blockDB.Delete([]byte("tip"))
			case "wrong network":
				cfg.Chain = config.ChainConfig{NetworkID: 3}
			case "lost marker":
				err = n.stateDB.Delete([]byte(genesisMarker))
			case "wrong block":
				err = n.blockStore.PutBlock(core.DefaultGenesisConfig([][crypto.AddressSize]byte{n.wallet.Address}).Build())
			case "wrong state":
				n.st.SetAccount(n.wallet.Address, &state.Account{Balance: 1})
				err = n.stateStore.SaveState(n.st)
			case "wrong tip":
				err = n.blockStore.UpdateTip(0, crypto.ZeroHash)
			case "consensus override":
				err = n.stateStore.SaveConsensusSnapshot([]byte(`{"validator_set":{"powers":{}}}`))
			case "missing block":
				err = n.blockDB.Delete(append([]byte("b:"), block.Hash[:]...))
			case "extra signature":
				signed := *block
				signed.Signature = []byte{1}
				err = n.blockStore.PutBlock(&signed)
			}
			n.shutdown()
			if err != nil {
				t.Fatal(err)
			}
			// When
			reopened, err := New(cfg, "")
			// Then
			if reopened != nil {
				reopened.shutdown()
			}
			if err == nil {
				t.Fatal("inconsistent mainnet store accepted")
			}
		})
	}
}

func TestAuthorizedGenesisMiner(t *testing.T) {
	t.Run("Given a provisioned genesis validator, When starting with its keystore, Then allow its approved identity", func(t *testing.T) {
		// Given
		w := genesisWallet(t)
		in := ceremonyInput(t)
		in.Validators[0].Address = crypto.ToHex(w.Address)
		in.Validators[0].PublicKey = hex.EncodeToString(w.PublicKey)
		cfg := approveGenesis(t, in, genesisWallet(t), genesisWallet(t))
		cfg.Node.MinerEnabled = true
		pw := crypto.ToHex(genesisWallet(t).Address)
		ks := filepath.Join(cfg.Node.DataDir, cfg.Node.KeystoreFile)
		// When
		node, err := New(cfg, pw)
		// Then
		if node != nil {
			node.shutdown()
		}
		if err == nil {
			t.Fatal("created unapproved validator")
		}
		if _, statErr := os.Stat(ks); !os.IsNotExist(statErr) {
			t.Fatal("unexpected keystore creation")
		}
		// Given
		if err = keystore.Encrypt(ks, pw, w); err != nil {
			t.Fatal(err)
		}
		// When
		node, err = New(cfg, pw)
		// Then
		if err != nil {
			t.Fatal(err)
		}
		defer node.shutdown()
		if node.wallet.Address != w.Address {
			t.Fatal("unexpected signer")
		}
	})
}

func TestGenesisSignerMismatch(t *testing.T) {
	t.Run("Given an unrelated encrypted wallet, When starting a validator, Then reject before opening stores", func(t *testing.T) {
		// Given
		cfg := approveGenesis(t, ceremonyInput(t), genesisWallet(t), genesisWallet(t))
		cfg.Node.MinerEnabled = true
		pw := crypto.ToHex(genesisWallet(t).Address)
		if err := keystore.Encrypt(filepath.Join(cfg.Node.DataDir, cfg.Node.KeystoreFile), pw, genesisWallet(t)); err != nil {
			t.Fatal(err)
		}
		// When
		n, err := New(cfg, pw)
		// Then
		if n != nil {
			n.shutdown()
		}
		if err == nil {
			t.Fatal("unapproved signer")
		}
		if _, err = os.Stat(filepath.Join(cfg.Node.DataDir, cfg.Storage.BlocksDir)); !os.IsNotExist(err) {
			t.Fatal("created database")
		}
	})
}

func TestSnapshotRoles(t *testing.T) {
	t.Run("Given post-genesis power changes, When restoring, Then require the approved identities", func(t *testing.T) {
		// Given
		in := ceremonyInput(t)
		n := &Node{cfg: approveGenesis(t, in, genesisWallet(t), genesisWallet(t))}
		if err := n.prepareGenesis(); err != nil {
			t.Fatal(err)
		}
		powers := map[string]uint64{}
		for i, v := range in.Validators {
			powers[v.Address] = uint64(i)
		}
		data := func() []byte {
			raw, err := json.Marshal(consensus.ConsensusSnapshot{ValidatorSet: consensus.ValidatorSetState{Powers: powers}})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}
		// When
		valid := n.checkSnapshotRoster(data(), 1)
		delete(powers, in.Validators[0].Address)
		powers[in.Treasury] = 1
		altered := n.checkSnapshotRoster(data(), 1)
		broken := n.checkSnapshotRoster([]byte("{"), 1)
		// Then
		if valid != nil || altered == nil || broken == nil {
			t.Fatal("incorrect snapshot decision")
		}
	})
}

func TestGenesisStorageErrors(t *testing.T) {
	for _, scenario := range []string{"closed block store", "closed state store", "wrong reserve", "absent tip block", "damaged tip", "unbound development"} {
		t.Run("Given "+scenario+", When verifying storage, Then propagate errors and never pin development state", func(t *testing.T) {
			// Given
			cfg := approveGenesis(t, ceremonyInput(t), genesisWallet(t), genesisWallet(t))
			n, err := New(cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			defer n.shutdown()
			// When
			switch scenario {
			case "closed block store":
				if err = n.blockDB.Close(); err != nil {
					t.Fatal(err)
				}
				err = n.checkGenesisStores()
			case "closed state store":
				if err = n.stateDB.Close(); err != nil {
					t.Fatal(err)
				}
				if n.checkGenesisStores() == nil {
					t.Fatal("unreadable state store accepted")
				}
				err = n.pinGenesis()
			case "wrong reserve":
				for a := range n.approval.Config.Allocations {
					n.approval.Config.Allocations[a]++
				}
				err = n.verifyMainnetTip()
			case "absent tip block":
				if err = n.blockStore.UpdateTip(1, crypto.ZeroHash); err != nil {
					t.Fatal(err)
				}
				err = n.verifyMainnetTip()
			case "damaged tip":
				if err = n.blockDB.Put([]byte("tip"), []byte{1}); err != nil {
					t.Fatal(err)
				}
				err = n.verifyMainnetTip()
			case "unbound development":
				dev := &Node{}
				if dev.pinGenesis() != nil || dev.verifyMainnetTip() != nil {
					t.Fatal("devnet requested mainnet storage")
				}
				return
			}
			// Then
			if err == nil {
				t.Fatal("storage failure ignored")
			}
		})
	}
}
