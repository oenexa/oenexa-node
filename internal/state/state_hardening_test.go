package state

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
)

type spyBatch struct {
	mu      sync.Mutex
	puts    map[string][]byte
	deletes [][]byte
	parent  *spyBackend
}

func (b *spyBatch) Put(k, v []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := make([]byte, len(v))
	copy(cp, v)
	b.puts[string(k)] = cp
}

func (b *spyBatch) Delete(k []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := make([]byte, len(k))
	copy(cp, k)
	b.deletes = append(b.deletes, cp)
}

func (b *spyBatch) Write() error {
	b.parent.mu.Lock()
	defer b.parent.mu.Unlock()
	b.parent.writeCount++
	for k, v := range b.puts {
		b.parent.data[k] = v
	}
	for _, k := range b.deletes {
		delete(b.parent.data, string(k))
	}
	return nil
}

type spyBackend struct {
	mu         sync.Mutex
	data       map[string][]byte
	putCount   int
	writeCount int
}

func newSpyBackend() *spyBackend {
	return &spyBackend{data: make(map[string][]byte)}
}

func (s *spyBackend) Put(k, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.putCount++
	cp := make([]byte, len(v))
	copy(cp, v)
	s.data[string(k)] = cp
	return nil
}

func (s *spyBackend) Get(k []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[string(k)]
	if !ok {
		return nil, nil
	}
	cp := make([]byte, len(v))
	copy(cp, v)
	return cp, nil
}

func (s *spyBackend) NewBatch() mpt.Batch {
	return &spyBatch{puts: make(map[string][]byte), parent: s}
}

func TestState_PreviewRootDoesNotMutateBackendOrDirty(t *testing.T) {
	backend := newSpyBackend()
	trie := mpt.New(backend)
	st := NewStateDBWithTrie(trie)

	alice := makeAddr(1)
	st.SetAccount(alice, &Account{Balance: 5_000_000, Nonce: 2})
	st.SetStorage(makeAddr(9), 1, 42)

	prevWrites := backend.writeCount
	prevPuts := backend.putCount

	preview := st.PreviewRoot()
	if preview == crypto.ZeroHash {
		t.Fatal("expected non-zero PreviewRoot")
	}
	if backend.writeCount != prevWrites || backend.putCount != prevPuts {
		t.Fatalf("PreviewRoot wrote to backend (puts %d->%d, writes %d->%d)",
			prevPuts, backend.putCount, prevWrites, backend.writeCount)
	}
	if st.Len() != 1 {
		t.Fatalf("expected dirty buffer preserved after PreviewRoot, got len=%d", st.Len())
	}

	committed := st.CommitRoot()
	if committed != preview {
		t.Fatalf("PreviewRoot %x != CommitRoot %x", preview, committed)
	}
}

func TestState_ShieldedOperationsFailClosedWithoutVerifier(t *testing.T) {
	st := NewStateDB()
	alice := makeAddr(10)
	bob := makeAddr(11)
	st.SetAccount(alice, &Account{Balance: 100 * core.OneONXC, Nonce: 0})
	st.CreditShieldedPool(50 * core.OneONXC)

	var nf [32]byte
	nf[0] = 0xAA
	var cm [32]byte
	cm[0] = 0xBB

	txUnshield := core.NewUnshield(bob, make([]byte, crypto.PublicKeySize), 0, 10*core.OneONXC, core.MinGasPrice, nf, []byte("fake_proof"))
	txUnshield.From = alice
	resU, err := ApplyTransaction(st, txUnshield, core.BlockGasLimit, nil, core.MinGasPrice)
	if err == nil && (resU == nil || resU.Success || !errors.Is(resU.Error, ErrShieldedPoolDisabled)) {
		t.Fatalf("expected default fail-closed rejection on TxUnshield, got err=%v res=%+v", err, resU)
	}
	if st.GetShieldedBalance() != 50*core.OneONXC || st.GetBalance(bob) != 0 {
		t.Fatal("shielded pool or recipient balance mutated on rejected unshield")
	}

	txShieldTx := &core.Transaction{
		Version:  1,
		ChainID:  core.ChainID,
		Type:     core.TxShieldedTransfer,
		From:     alice,
		Nonce:    1,
		GasLimit: core.GasShieldedTransfer,
		GasPrice: core.MinGasPrice,
		Data:     make([]byte, 64),
	}
	resST, err := ApplyTransaction(st, txShieldTx, core.BlockGasLimit, nil, core.MinGasPrice)
	if err == nil && (resST == nil || resST.Success || !errors.Is(resST.Error, ErrShieldedPoolDisabled)) {
		t.Fatalf("expected default fail-closed rejection on TxShieldedTransfer, got err=%v res=%+v", err, resST)
	}

	txShield := core.NewShield(alice, make([]byte, crypto.PublicKeySize), 2, core.OneONXC, core.MinGasPrice, cm, nil)
	resS, err := ApplyTransaction(st, txShield, core.BlockGasLimit, nil, core.MinGasPrice)
	if err == nil && (resS == nil || resS.Success || !errors.Is(resS.Error, ErrShieldedPoolDisabled)) {
		t.Fatalf("expected default fail-closed rejection on TxShield without verifier, got err=%v res=%+v", err, resS)
	}

	// Register explicit verifier enforcing proof tag "VALID_ZK_PROOF".
	st.SetShieldedVerifier(func(_ *DB, tx *core.Transaction) error {
		if tx.Type == core.TxShield {
			return nil
		}
		if tx.Type == core.TxUnshield && len(tx.Data) >= 32+len("VALID_ZK_PROOF") && string(tx.Data[32:]) == "VALID_ZK_PROOF" {
			return nil
		}
		if tx.Type == core.TxShieldedTransfer && len(tx.Data) >= 64+len("VALID_ZK_PROOF") && string(tx.Data[64:]) == "VALID_ZK_PROOF" {
			return nil
		}
		return errors.New("invalid zero-knowledge proof")
	})

	// Valid unshield with accepted proof succeeds; bad proof still rejected.
	badProof := core.NewUnshield(bob, make([]byte, crypto.PublicKeySize), 3, 10*core.OneONXC, core.MinGasPrice, nf, []byte("FORGED"))
	badProof.From = alice
	if res, err := ApplyTransaction(st, badProof, core.BlockGasLimit, nil, core.MinGasPrice); err != nil {
		if !strings.Contains(err.Error(), "zero-knowledge") {
			t.Fatalf("unexpected error for forged ZK proof: %v", err)
		}
	} else if res != nil && res.Success {
		t.Fatal("forged ZK proof must fail")
	}

	validProof := core.NewUnshield(bob, make([]byte, crypto.PublicKeySize), 4, 10*core.OneONXC, core.MinGasPrice, nf, []byte("VALID_ZK_PROOF"))
	validProof.From = alice
	res, err := ApplyTransaction(st, validProof, core.BlockGasLimit, nil, core.MinGasPrice)
	if err != nil || !res.Success {
		t.Fatalf("valid verified unshield failed: err=%v res=%+v", err, res)
	}
	if st.GetBalance(bob) != 10*core.OneONXC || st.GetShieldedBalance() != 40*core.OneONXC {
		t.Fatalf("post-unshield balances wrong: bob=%d pool=%d", st.GetBalance(bob), st.GetShieldedBalance())
	}
}

func TestState_TxStakeAndTxUnstakeConserveSupply(t *testing.T) {
	st := NewStateDB()
	alice := makeAddr(21)
	val := makeAddr(22)
	initial := uint64(5_000 * core.OneONXC)
	st.SetAccount(alice, &Account{Balance: initial, Nonce: 0})

	txStake := &core.Transaction{
		Version:  1,
		ChainID:  core.ChainID,
		Type:     core.TxStake,
		Nonce:    0,
		From:     alice,
		To:       val,
		Amount:   1_000 * core.OneONXC,
		GasLimit: core.GasStake,
		GasPrice: core.MinGasPrice,
	}
	res1, err := ApplyTransaction(st, txStake, core.BlockGasLimit, nil, core.MinGasPrice)
	if err != nil || !res1.Success {
		t.Fatalf("TxStake failed: err=%v res=%+v", err, res1)
	}
	if got := GetBondedStake(st, alice, val); got != 1_000*core.OneONXC {
		t.Fatalf("bonded stake: want %d, got %d", 1_000*core.OneONXC, got)
	}
	if got := st.TotalSupply(); got != initial-res1.BurnedFee {
		t.Fatalf("supply conservation violated on TxStake: want %d, got %d", initial-res1.BurnedFee, got)
	}

	txUnstake := &core.Transaction{
		Version:  1,
		ChainID:  core.ChainID,
		Type:     core.TxUnstake,
		Nonce:    1,
		From:     alice,
		To:       val,
		Amount:   400 * core.OneONXC,
		GasLimit: core.GasUnstake,
		GasPrice: core.MinGasPrice,
	}
	res2, err := ApplyTransaction(st, txUnstake, core.BlockGasLimit, nil, core.MinGasPrice)
	if err != nil || !res2.Success {
		t.Fatalf("TxUnstake failed: err=%v res=%+v", err, res2)
	}
	if got := GetBondedStake(st, alice, val); got != 600*core.OneONXC {
		t.Fatalf("bonded stake after partial unstake: want %d, got %d", 600*core.OneONXC, got)
	}
	if got := st.TotalSupply(); got != initial-res1.BurnedFee-res2.BurnedFee {
		t.Fatalf("supply conservation violated on TxUnstake")
	}

	// Over-unstaking must fail cleanly.
	txOver := &core.Transaction{
		Version:  1,
		ChainID:  core.ChainID,
		Type:     core.TxUnstake,
		Nonce:    2,
		From:     alice,
		To:       val,
		Amount:   700 * core.OneONXC,
		GasLimit: core.GasUnstake,
		GasPrice: core.MinGasPrice,
	}
	res3, err := ApplyTransaction(st, txOver, core.BlockGasLimit, nil, core.MinGasPrice)
	if err == nil && res3 != nil && res3.Success {
		t.Fatal("expected over-unstake to fail")
	}
	if got := GetBondedStake(st, alice, val); got != 600*core.OneONXC {
		t.Fatalf("bonded stake changed after failed unstake: got %d", got)
	}
}

func TestState_ApplyBlockParallelDeterministic(t *testing.T) {
	valAddr := makeAddr(99)
	const n = 24
	senders := make([][crypto.AddressSize]byte, n)
	recvs := make([][crypto.AddressSize]byte, n)
	txs := make([]*core.Transaction, n)

	baseState := NewStateDB()
	for i := 0; i < n; i++ {
		senders[i] = makeAddr(byte(100 + i))
		recvs[i] = makeAddr(byte(200 + i))
		baseState.SetAccount(senders[i], &Account{Balance: 10_000, Nonce: 0})
		txs[i] = &core.Transaction{
			Version:  1,
			ChainID:  core.ChainID,
			Type:     core.TxTransfer,
			Nonce:    0,
			From:     senders[i],
			To:       recvs[i],
			Amount:   50,
			GasLimit: core.GasTransfer,
			GasPrice: core.MinGasPrice,
		}
	}

	blk := &core.Block{
		Header: core.BlockHeader{
			Height:        1,
			ValidatorAddr: valAddr,
			BaseFee:       core.MinGasPrice,
			GasLimit:      core.BlockGasLimit,
		},
		Txs: txs,
	}

	seqState := baseState.Snapshot()
	seqRes, err := ApplyBlock(seqState, blk, valAddr, nil)
	if err != nil {
		t.Fatalf("ApplyBlock: %v", err)
	}
	seqRoot := seqState.CommitRoot()

	for run := 0; run < 10; run++ {
		parState := baseState.Snapshot()
		parRes, err := ApplyBlockParallel(parState, blk, valAddr, nil)
		if err != nil {
			t.Fatalf("run %d ApplyBlockParallel: %v", run, err)
		}
		if parState.CommitRoot() != seqRoot {
			t.Fatalf("run %d parallel state root diverged from sequential", run)
		}
		if parRes.GasUsed != seqRes.GasUsed || parRes.BurnedFees != seqRes.BurnedFees || parRes.ValidatorTip != seqRes.ValidatorTip {
			t.Fatalf("run %d block totals diverged: par=%+v seq=%+v", run, parRes, seqRes)
		}
	}
}
