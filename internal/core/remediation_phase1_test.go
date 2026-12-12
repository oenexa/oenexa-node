package core

import (
	"math"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase1_NextBaseFeeConvergesToMinAndNeverUnderflows(t *testing.T) {
	bf := InitialBaseFee
	for i := 0; i < 20; i++ {
		bf = NextBaseFee(bf, 0)
	}
	if bf != MinBaseFee {
		t.Fatalf("empty blocks failed to converge BaseFee from InitialBaseFee (%d) to MinBaseFee (%d): stuck at %d", InitialBaseFee, MinBaseFee, bf)
	}
	if got := NextBaseFee(0, 0); got != MinBaseFee {
		t.Fatalf("NextBaseFee(0, 0) = %d, want %d", got, MinBaseFee)
	}
	if got := NextBaseFee(0, TargetBlockGas()); got != MinBaseFee {
		t.Fatalf("NextBaseFee(0, target) = %d, want %d", got, MinBaseFee)
	}
	maxFast, _ := FeeEstimate(math.MaxUint64, FeeTierFast)
	if maxFast != math.MaxUint64 {
		t.Fatalf("FeeEstimate(MaxUint64, Fast) wrapped to %d", maxFast)
	}
}

func TestPhase1_StrictMerkleRootAndDuplicateTxRejection(t *testing.T) {
	h1 := crypto.Hash256([]byte("tx1"))
	h2 := crypto.Hash256([]byte("tx2"))
	h3 := crypto.Hash256([]byte("tx3"))

	oddRoot := ComputeStrictMerkleRoot([][crypto.HashSize]byte{h1, h2, h3})
	dupRoot := ComputeStrictMerkleRoot([][crypto.HashSize]byte{h1, h2, h3, h3})
	if oddRoot == dupRoot {
		t.Fatal("ComputeStrictMerkleRoot vulnerable to CVE-2012-2459 odd-leaf duplication")
	}

	combined := crypto.HashMany(h1[:], h2[:])
	if ComputeStrictMerkleRoot([][crypto.HashSize]byte{h1, h2}) == ComputeStrictMerkleRoot([][crypto.HashSize]byte{combined}) {
		t.Fatal("ComputeStrictMerkleRoot vulnerable to leaf/branch second-preimage aliasing")
	}

	w, _ := crypto.NewWallet()
	tx := NewTransfer(w.Address, w.Address, w.PublicKey, 0, 10, InitialBaseFee)
	_ = tx.Sign(w.PrivateKey)
	if _, err := NewBlock(1, crypto.ZeroHash, crypto.ZeroHash, time.Now().UnixNano(), w.Address, []*Transaction{tx, tx}, GasTransfer*2, InitialBaseFee, 0); err == nil {
		t.Fatal("NewBlock must reject duplicate transaction hashes")
	}

	blk, err := NewBlock(1, crypto.ZeroHash, crypto.ZeroHash, time.Now().UnixNano(), w.Address, []*Transaction{tx}, GasTransfer, InitialBaseFee, 0)
	if err != nil {
		t.Fatalf("NewBlock single tx: %v", err)
	}
	blk.Txs = append(blk.Txs, tx)
	if err := blk.ValidateBasic(); err == nil {
		t.Fatal("ValidateBasic must reject duplicate/uncommitted block transaction mutation")
	}
}

func TestPhase1_GenesisValidateEnforcesPremineCap(t *testing.T) {
	w, _ := crypto.NewWallet()
	cfg := &GenesisConfig{
		ChainID:     ChainID,
		Timestamp:   100,
		Allocations: map[[crypto.AddressSize]byte]uint64{w.Address: GenesisPremine + 1},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected Validate error when allocations exceed GenesisPremine")
	}

	zeroAlloc := &GenesisConfig{
		ChainID:     ChainID,
		Timestamp:   100,
		Allocations: map[[crypto.AddressSize]byte]uint64{{}: 10},
	}
	if err := zeroAlloc.Validate(); err == nil {
		t.Fatal("expected Validate error for zero-address genesis allocation")
	}
}
