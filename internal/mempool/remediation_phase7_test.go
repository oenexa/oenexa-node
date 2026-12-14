package mempool

import (
	"errors"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/shielded"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/zk"
)

func TestPhase7_MempoolShieldedZKAdmissionAndFailClosed(t *testing.T) {
	keys, err := zk.SetupDevShieldedKeys()
	if err != nil {
		t.Fatalf("SetupDevShieldedKeys: %v", err)
	}

	alice, _ := crypto.NewWallet()
	st := state.NewStateDB()
	st.SetAccount(alice.Address, &state.Account{Balance: 100_000, Nonce: 0})

	aliceSK, _ := zk.SecretScalarFromBytes(alice.PrivateKey)
	aliceOwner, _ := zk.OwnerHashFromSpendingKey(aliceSK)
	rho, _ := zk.RandomCanonicalScalar()
	rcm, _ := zk.RandomCanonicalScalar()

	cm, proof, err := zk.ProveShield(keys, 1000, alice.Address, core.ChainID, aliceOwner, rho, rcm)
	if err != nil {
		t.Fatalf("ProveShield: %v", err)
	}
	data, err := shielded.EncodeShieldData(cm, 1000, proof)
	if err != nil {
		t.Fatal(err)
	}
	tx := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShield,
		Nonce: 0, From: alice.Address, Amount: 1000,
		GasLimit: core.GasShield, GasPrice: core.MinGasPrice,
		PublicKey: alice.PublicKey, Data: data,
	}
	_ = tx.Sign(alice.PrivateKey)

	mp := New(0)
	// When no shielded verifier is configured, mempool rejects shielded transactions fail-closed.
	if err := mp.ValidateTxStateForPool(tx, st, core.MinBaseFee); !errors.Is(err, state.ErrShieldedPoolDisabled) {
		t.Fatalf("expected ErrShieldedPoolDisabled in unconfigured mempool, got %v", err)
	}

	// Attach Groth16 ZK verifier: valid tx admits cleanly, tampered proof fails upfront.
	st.SetShieldedVerifier(state.NewStrictShieldedVerifier(zk.NewShieldedZKVerifier(keys.VK)))
	if err := mp.ValidateTxStateForPool(tx, st, core.MinBaseFee); err != nil {
		t.Fatalf("expected valid Groth16 TxShield to pass mempool check: %v", err)
	}

	badProof := append([]byte(nil), proof...)
	badProof[len(badProof)-1] ^= 0xff
	badData, _ := shielded.EncodeShieldData(cm, 1000, badProof)
	badTx := *tx
	badTx.Data = badData
	_ = badTx.Sign(alice.PrivateKey)
	if err := mp.ValidateTxStateForPool(&badTx, st, core.MinBaseFee); err == nil {
		t.Fatal("expected forged Groth16 proof to be rejected before entering mempool")
	}
}
