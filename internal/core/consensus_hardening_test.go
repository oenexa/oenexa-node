package core

import (
	"bytes"
	"math/big"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
)

func TestCore_ChainIDReplayProtection(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}

	tx := NewTransfer(w.Address, w.Address, w.PublicKey, 0, 100, MinGasPrice)
	tx.ChainID = ChainID
	if err := tx.Sign(w.PrivateKey); err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if err := tx.BasicValidate(); err != nil {
		t.Fatalf("BasicValidate valid tx: %v", err)
	}

	// Replaying a mainnet tx on testnet (ChainID = 2) must fail ValidateForChain.
	if err := tx.ValidateForChain(2); err == nil {
		t.Fatal("expected ValidateForChain(2) to reject ChainID=1 transaction")
	}

	// Zero ChainID must be rejected even if signed with ChainID=0.
	zeroTx := NewTransfer(w.Address, w.Address, w.PublicKey, 1, 100, MinGasPrice)
	zeroTx.ChainID = 0
	_ = zeroTx.Sign(w.PrivateKey)
	if err := zeroTx.BasicValidate(); err == nil {
		t.Fatal("expected BasicValidate to reject ChainID == 0")
	}

	// Changing ChainID after signing must invalidate the ML-DSA-65 signature.
	tampered := NewTransfer(w.Address, w.Address, w.PublicKey, 2, 100, MinGasPrice)
	tampered.ChainID = 1
	_ = tampered.Sign(w.PrivateKey)
	tampered.ChainID = 99
	tampered.Hash = tampered.ComputeHash()
	if err := tampered.BasicValidate(); err == nil {
		t.Fatal("expected BasicValidate to reject tx whose ChainID was altered after signing")
	}
}

func TestCore_BasicValidateRejectsBadTypeAndOversizedData(t *testing.T) {
	w, _ := crypto.NewWallet()

	badType := NewTransfer(w.Address, w.Address, w.PublicKey, 0, 10, MinGasPrice)
	badType.Type = TxType(0xFE)
	_ = badType.Sign(w.PrivateKey)
	if err := badType.BasicValidate(); err == nil {
		t.Fatal("expected BasicValidate to reject unknown TxType 0xFE")
	}

	bigTx := NewTransfer(w.Address, w.Address, w.PublicKey, 1, 10, MinGasPrice)
	bigTx.Data = make([]byte, MaxTxDataSize+1)
	_ = bigTx.Sign(w.PrivateKey)
	if err := bigTx.BasicValidate(); err == nil {
		t.Fatal("expected BasicValidate to reject oversized tx.Data > MaxTxDataSize")
	}
}

func TestCore_NegativeTimestampEncodingDistinctFromZero(t *testing.T) {
	hZero := &BlockHeader{Version: ProtocolVersion, Height: 1, Timestamp: 0, GasLimit: BlockGasLimit, BaseFee: InitialBaseFee}
	hNeg := &BlockHeader{Version: ProtocolVersion, Height: 1, Timestamp: -1, GasLimit: BlockGasLimit, BaseFee: InitialBaseFee}
	if bytes.Equal(hZero.Encode(), hNeg.Encode()) {
		t.Fatal("BlockHeader.Encode collided negative timestamp -1 with 0")
	}

	txZero := &Transaction{Version: 1, ChainID: ChainID, Type: TxTransfer, Timestamp: 0}
	txNeg := &Transaction{Version: 1, ChainID: ChainID, Type: TxTransfer, Timestamp: -1}
	if bytes.Equal(txZero.SigningPayload(), txNeg.SigningPayload()) {
		t.Fatal("Transaction.SigningPayload collided negative timestamp -1 with 0")
	}
}

func TestCore_BlockValidateBasicCatchesSpoofedHashAndHeader(t *testing.T) {
	blk, err := NewBlock(1, crypto.ZeroHash, crypto.ZeroHash, time.Now().UnixNano(), [crypto.AddressSize]byte{1}, nil, 0, InitialBaseFee, 0)
	if err != nil {
		t.Fatalf("NewBlock: %v", err)
	}
	if err := blk.ValidateBasic(); err != nil {
		t.Fatalf("valid block failed ValidateBasic: %v", err)
	}

	spoof := *blk
	spoof.Hash[0] ^= 0xFF
	if err := spoof.ValidateBasic(); err == nil {
		t.Fatal("expected ValidateBasic to reject mismatched blk.Hash")
	}

	badVer := *blk
	badVer.Header.Version = 99
	badVer.Hash = badVer.ComputeHash()
	if err := badVer.ValidateBasic(); err == nil {
		t.Fatal("expected ValidateBasic to reject bad header version")
	}

	badGas := *blk
	badGas.Header.GasLimit = 123
	badGas.Hash = badGas.ComputeHash()
	if err := badGas.ValidateBasic(); err == nil {
		t.Fatal("expected ValidateBasic to reject non-protocol GasLimit")
	}
}

func TestCore_GenesisStateRootMatchesMPT(t *testing.T) {
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	cfg := DefaultGenesisConfig([][crypto.AddressSize]byte{w1.Address, w2.Address})
	gen := cfg.Build()

	tr := mpt.New(nil)
	for addr, bal := range cfg.Allocations {
		valHash := mpt.EncodeAccountHash(0, bal, crypto.ZeroHash, crypto.ZeroHash)
		if err := tr.Update(addr, valHash); err != nil {
			t.Fatalf("trie.Update: %v", err)
		}
	}
	if gen.Header.StateRoot != tr.Root() {
		t.Fatalf("genesis StateRoot %x does not match SMT root %x", gen.Header.StateRoot, tr.Root())
	}
}

func TestCore_NetCirculatingSupplyAccountsForBurns(t *testing.T) {
	gross := CirculatingSupply(10)
	burned := uint64(50_000)
	net := NetCirculatingSupply(10, burned)
	if net != gross-burned {
		t.Fatalf("NetCirculatingSupply: want %d, got %d", gross-burned, net)
	}
}

func TestCore_SolvencySumTreeOddSumAndProofChecks(t *testing.T) {
	leaves := []ClientLiabilityLeaf{
		{AccountID: "alice", Balance: big.NewInt(1000)},
		{AccountID: "bob", Balance: big.NewInt(2500)},
		{AccountID: "charlie", Balance: big.NewInt(750)},
	}
	tree, err := NewSolvencySumTree(leaves)
	if err != nil {
		t.Fatalf("NewSolvencySumTree: %v", err)
	}
	expected := big.NewInt(4250)
	if tree.Root.Sum.Cmp(expected) != 0 {
		t.Fatalf("odd-leaf Root.Sum: want %s, got %s", expected, tree.Root.Sum)
	}

	proof, err := tree.GenerateProof("charlie")
	if err != nil {
		t.Fatalf("GenerateProof(charlie): %v", err)
	}
	ok, err := VerifySolvencyProof(tree.Root, proof)
	if err != nil || !ok {
		t.Fatalf("VerifySolvencyProof(charlie): ok=%v err=%v", ok, err)
	}

	// Length-prefixed leaf hashing prevents boundary collisions ("ab","12") vs ("a","b12").
	h1 := HashLiabilityLeaf("ab", big.NewInt(100))
	h2 := HashLiabilityLeaf("a", new(big.Int).SetBytes(append([]byte{'b'}, big.NewInt(100).Bytes()...)))
	if h1 == h2 {
		t.Fatal("HashLiabilityLeaf domain collision without delimiter")
	}

	// Mismatched IsLeft length must fail safely instead of panicking.
	badLen := *proof
	badLen.IsLeft = nil
	if ok, err := VerifySolvencyProof(tree.Root, &badLen); err == nil || ok {
		t.Fatalf("expected error on mismatched IsLeft/Siblings length, got ok=%v err=%v", ok, err)
	}

	// Forged root with smaller claimed total sum than verified path sum must fail even if hash matches.
	forgedRoot := &SumTreeNode{Hash: tree.Root.Hash, Sum: big.NewInt(1)}
	if ok, err := VerifySolvencyProof(forgedRoot, proof); err == nil || ok {
		t.Fatalf("expected forged root sum rejection, got ok=%v err=%v", ok, err)
	}
}
