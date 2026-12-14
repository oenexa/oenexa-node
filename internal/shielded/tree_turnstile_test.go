package shielded

import (
	"crypto/rand"
	"io"
	"testing"
)

func TestTree_Accumulation(t *testing.T) {
	tree := NewNoteCommitmentTree()
	if tree.LeafCount() != 0 {
		t.Fatal("new tree should have 0 leaves")
	}
	emptyRoot := tree.Root()

	var leaves [5][32]byte
	for i := 0; i < 5; i++ {
		leaves[i][0] = byte(i + 1)
		idx, err := tree.Append(leaves[i])
		if err != nil {
			t.Fatalf("Append %d failed: %v", i, err)
		}
		if idx != uint32(i) {
			t.Errorf("expected idx %d, got %d", i, idx)
		}
	}
	if tree.LeafCount() != 5 {
		t.Errorf("expected 5 leaves, got %d", tree.LeafCount())
	}

	root := tree.Root()
	if root == emptyRoot {
		t.Fatal("root should have changed after appends")
	}

	// Witness generation and verification for all leaves
	for i := uint32(0); i < 5; i++ {
		path, err := tree.Witness(i)
		if err != nil {
			t.Fatalf("Witness %d failed: %v", i, err)
		}
		if !VerifyWitness(leaves[i], i, root, path) {
			t.Fatalf("VerifyWitness failed for leaf %d", i)
		}
		// Sibling verification with wrong leaf should fail
		var wrongLeaf [32]byte
		wrongLeaf[0] = 99
		if VerifyWitness(wrongLeaf, i, root, path) {
			t.Fatalf("VerifyWitness should fail with wrong leaf for index %d", i)
		}
	}

	// Witness out of bounds
	_, err := tree.Witness(10)
	if err == nil {
		t.Fatal("expected error on out of bounds witness")
	}

	// VerifyWitness with invalid path length
	if VerifyWitness(leaves[0], 0, root, nil) {
		t.Fatal("VerifyWitness should return false for invalid path length")
	}

	// Clone check
	treeClone := tree.Clone()
	if treeClone.LeafCount() != 5 || treeClone.Root() != root {
		t.Fatal("tree clone mismatch")
	}
}

func TestTurnstile_SupplyConservation(t *testing.T) {
	total := uint64(1_000_000)
	ts := NewTurnstile(total)

	// Invariant hold initially
	if err := ts.VerifyInvariant(total); err != nil {
		t.Fatalf("initial invariant check failed: %v", err)
	}

	// Shield 300,000
	if err := ts.Shield(300_000); err != nil {
		t.Fatalf("Shield failed: %v", err)
	}
	tr, sh := ts.Balances()
	if tr != 700_000 || sh != 300_000 {
		t.Errorf("unexpected balances: tr=%d, sh=%d", tr, sh)
	}
	if err := ts.VerifyInvariant(total); err != nil {
		t.Fatalf("post-shield invariant failed: %v", err)
	}

	// Shield zero / excessive error
	if err := ts.Shield(0); err == nil {
		t.Fatal("expected error on shield 0")
	}
	if err := ts.Shield(800_000); err == nil {
		t.Fatal("expected error on excessive shield")
	}

	// Unshield 100,000
	if err := ts.Unshield(100_000); err != nil {
		t.Fatalf("Unshield failed: %v", err)
	}
	tr, sh = ts.Balances()
	if tr != 800_000 || sh != 200_000 {
		t.Errorf("unexpected balances after unshield: tr=%d, sh=%d", tr, sh)
	}
	if err := ts.VerifyInvariant(total); err != nil {
		t.Fatalf("post-unshield invariant failed: %v", err)
	}

	// Unshield zero / excessive error
	if err := ts.Unshield(0); err == nil {
		t.Fatal("expected error on unshield 0")
	}
	if err := ts.Unshield(500_000); err == nil {
		t.Fatal("expected error on excessive unshield")
	}

	// Invariant violation check
	if err := ts.VerifyInvariant(999_999); err == nil {
		t.Fatal("expected error on invariant violation")
	}

	// Snapshot
	snap := ts.Snapshot()
	str, ssh := snap.Balances()
	if str != tr || ssh != sh {
		t.Fatal("snapshot mismatch")
	}
}

func TestViewingKey_PaymentDisclosure(t *testing.T) {
	sk := []byte("spending-key-1234")
	vk := DeriveViewingKey(sk)

	note, _ := NewNote([]byte("merchant-pk"), 1500, []byte("order-888"))
	var txHash [32]byte
	txHash[0] = 0xAA

	// 1. Create and verify payment proof
	proof, err := CreatePaymentProof(note, sk, txHash)
	if err != nil {
		t.Fatalf("CreatePaymentProof failed: %v", err)
	}
	if !VerifyPaymentProof(proof, vk, txHash, []byte("merchant-pk"), 1500) {
		t.Fatal("valid payment proof failed verification")
	}

	// 2. Error on nil note or empty spending key
	_, err = CreatePaymentProof(nil, sk, txHash)
	if err == nil {
		t.Fatal("expected error for nil note")
	}
	_, err = CreatePaymentProof(note, nil, txHash)
	if err == nil {
		t.Fatal("expected error for empty spending key")
	}

	// 3. Verify failure cases
	if VerifyPaymentProof(nil, vk, txHash, []byte("merchant-pk"), 1500) {
		t.Fatal("expected false for nil proof")
	}
	var wrongTxHash [32]byte
	if VerifyPaymentProof(proof, vk, wrongTxHash, []byte("merchant-pk"), 1500) {
		t.Fatal("expected false for wrong tx hash")
	}
	if VerifyPaymentProof(proof, vk, txHash, []byte("merchant-pk"), 9999) {
		t.Fatal("expected false for wrong value")
	}
	if VerifyPaymentProof(proof, vk, txHash, []byte("wrong-recipient"), 1500) {
		t.Fatal("expected false for wrong recipient PK")
	}
	otherVK := DeriveViewingKey([]byte("other-key"))
	if VerifyPaymentProof(proof, otherVK, txHash, []byte("merchant-pk"), 1500) {
		t.Fatal("expected false for wrong viewing key")
	}
}

// Edge case for full tree error check
func TestTree_FullError(t *testing.T) {
	origMax := MaxTreeLeaves
	MaxTreeLeaves = 1
	defer func() { MaxTreeLeaves = origMax }()

	tree := NewNoteCommitmentTree()
	var cm [32]byte
	cm[0] = 1
	if _, err := tree.Append(cm); err != nil {
		t.Fatalf("first append failed: %v", err)
	}
	if _, err := tree.Append(cm); err == nil {
		t.Fatal("expected error on full tree append")
	}
}

func TestTree_FindCommitment(t *testing.T) {
	tree := NewNoteCommitmentTree()
	var cm1, cm2, missing [32]byte
	cm1[0] = 0x11
	cm2[0] = 0x22
	missing[0] = 0x99

	if _, err := tree.Append(cm1); err != nil {
		t.Fatal(err)
	}
	if _, err := tree.Append(cm2); err != nil {
		t.Fatal(err)
	}
	idx, ok := tree.FindCommitment(cm2)
	if !ok || idx != 1 {
		t.Fatalf("expected cm2 at index 1, got ok=%v idx=%d", ok, idx)
	}
	if _, ok := tree.FindCommitment(missing); ok {
		t.Fatal("expected missing commitment not found")
	}
}

func TestNote_RandErrors(t *testing.T) {
	// Exercise NewNote error branches using failing entropy reader
	origReader := rand.Reader
	defer func() { rand.Reader = origReader }()

	rand.Reader = &failingRandReader{failAfter: 0}
	_, err := NewNote([]byte("pk"), 100, nil)
	if err == nil {
		t.Fatal("expected error on failing rand reader for rho")
	}

	rand.Reader = &failingRandReader{failAfter: 32}
	_, err = NewNote([]byte("pk"), 100, nil)
	if err == nil {
		t.Fatal("expected error on failing rand reader for rcm")
	}
}

type failingRandReader struct {
	readBytes int
	failAfter int
}

func (m *failingRandReader) Read(p []byte) (n int, err error) {
	if m.readBytes >= m.failAfter {
		return 0, io.ErrUnexpectedEOF
	}
	toRead := len(p)
	if m.readBytes+toRead > m.failAfter {
		toRead = m.failAfter - m.readBytes
	}
	for i := 0; i < toRead; i++ {
		p[i] = 1
	}
	m.readBytes += toRead
	if m.readBytes >= m.failAfter && toRead < len(p) {
		return toRead, io.ErrUnexpectedEOF
	}
	return toRead, nil
}
