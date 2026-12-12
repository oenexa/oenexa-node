package mpt

import (
	"bytes"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

type stubPersistentBackend struct {
	*mapBackend
}

func TestPhase2_RejectAllZeroSingleLeafProofAndCorruptRoot(t *testing.T) {
	trie := New(nil)
	addr := makeAddr(11)
	val := makeHash(99)
	if err := trie.Update(addr, val); err != nil {
		t.Fatalf("Update: %v", err)
	}
	proof, err := trie.Prove(addr)
	if err != nil {
		t.Fatalf("Prove: %v", err)
	}
	if !VerifyProof(trie.Root(), addr, val, proof) {
		t.Fatal("valid single-leaf proof failed")
	}

	// Forged all-zero proof must never validate against a single-leaf or empty trie.
	forged := make([][32]byte, trieDepth)
	if VerifyProof(trie.Root(), addr, val, forged) {
		t.Fatal("VerifyProof accepted forged all-zero proof on single-leaf trie")
	}
	if VerifyProof(zeroHash, addr, zeroHash, forged) {
		t.Fatal("VerifyProof accepted all-zero proof on empty trie")
	}

	// Stripping the compact-leaf sentinel at depth < trieDepth-1 must be rejected.
	if err := trie.Update(makeAddr(12), makeHash(100)); err != nil {
		t.Fatalf("Update second leaf: %v", err)
	}
	p2, err := trie.Prove(addr)
	if err != nil {
		t.Fatalf("Prove two-leaf: %v", err)
	}
	if !VerifyProof(trie.Root(), addr, val, p2) {
		t.Fatal("valid two-leaf proof failed")
	}
	leafEnc := make([]byte, leafNodeLen)
	leafEnc[0] = nodeTypeLeaf
	copy(leafEnc[1:], addr[:])
	copy(leafEnc[1+crypto.AddressSize:], val[:])
	leafHash := crypto.Hash256(leafEnc)
	for i := range p2 {
		if p2[i] == leafHash && i < trieDepth-1 {
			malleable := make([][32]byte, len(p2))
			copy(malleable, p2)
			malleable[i] = zeroHash
			if VerifyProof(trie.Root(), addr, val, malleable) {
				t.Fatalf("VerifyProof accepted stripped sentinel at depth %d", i)
			}
			break
		}
	}

	// LoadRoot must reject corrupted non-32-byte metadata.
	b := newMapBackend()
	_ = b.Put([]byte("t:root"), []byte{1, 2, 3})
	if _, err := LoadRoot(b); err == nil {
		t.Fatal("expected LoadRoot error for truncated root")
	}
}

func TestPhase2_ProveAndVerifyExclusion(t *testing.T) {
	trie := New(nil)
	absent := makeAddr(250)

	// Case 1: Empty trie exclusion.
	exEmpty, err := trie.ProveExclusion(absent)
	if err != nil {
		t.Fatalf("ProveExclusion empty: %v", err)
	}
	if !VerifyExclusionProof(trie.Root(), absent, exEmpty) {
		t.Fatal("empty exclusion proof failed verification")
	}

	// Case 2: Conflict compact leaf sharing prefix with absent address.
	a1 := makeAddr(1)
	if err := trie.Update(a1, makeHash(1)); err != nil {
		t.Fatalf("Update a1: %v", err)
	}
	if _, err := trie.Prove(absent); err == nil {
		t.Fatal("expected Prove to fail for absent key")
	}
	exLeaf, err := trie.ProveExclusion(absent)
	if err != nil {
		t.Fatalf("ProveExclusion conflict leaf: %v", err)
	}
	if !VerifyExclusionProof(trie.Root(), absent, exLeaf) {
		t.Fatal("conflict-leaf exclusion proof failed")
	}
	if VerifyExclusionProof(trie.Root(), a1, exLeaf) {
		t.Fatal("VerifyExclusionProof accepted proof for existing address")
	}
	// Wrong root must fail.
	if VerifyExclusionProof(makeHash(777), absent, exLeaf) {
		t.Fatal("VerifyExclusionProof accepted wrong root")
	}

	// Case 3: Empty branch subtree in populated trie.
	a2 := makeAddr(2)
	_ = trie.Update(a2, makeHash(2))
	a3 := makeAddr(3)
	_ = trie.Update(a3, makeHash(3))
	exSub, err := trie.ProveExclusion(absent)
	if err != nil {
		t.Fatalf("ProveExclusion populated: %v", err)
	}
	if !VerifyExclusionProof(trie.Root(), absent, exSub) {
		t.Fatal("populated trie exclusion proof failed")
	}
}

func TestPhase2_DeleteCanonicalCollapseAndZeroRootPersistence(t *testing.T) {
	backend := &stubPersistentBackend{newMapBackend()}
	t1 := New(backend)
	if !t1.IsPersistent() {
		t.Fatal("expected external backend trie IsPersistent() == true")
	}
	if New(nil).IsPersistent() {
		t.Fatal("expected in-memory New(nil) trie IsPersistent() == false")
	}

	a := makeAddr(1)
	b := makeAddr(2)
	_ = t1.Update(a, makeHash(10))
	_ = t1.Update(b, makeHash(20))
	_ = t1.Commit()

	// Deleting a must collapse Branch(Leaf(a), Leaf(b)) to canonical Leaf(b).
	if err := t1.Delete(a); err != nil {
		t.Fatalf("Delete a: %v", err)
	}
	fresh := New(nil)
	_ = fresh.Update(b, makeHash(20))
	if t1.Root() != fresh.Root() {
		t.Fatalf("collapsed root mismatch: got %x, want %x", t1.Root(), fresh.Root())
	}

	// Deleting the final leaf must reset t:root to zeroHash on Commit even when nodeCache is empty.
	if err := t1.Delete(b); err != nil {
		t.Fatalf("Delete b: %v", err)
	}
	if t1.Root() != zeroHash {
		t.Fatalf("expected empty trie root after deleting final leaf, got %x", t1.Root())
	}
	if err := t1.Commit(); err != nil {
		t.Fatalf("Commit after deleting final leaf: %v", err)
	}
	loaded, err := LoadRoot(backend)
	if err != nil {
		t.Fatalf("LoadRoot: %v", err)
	}
	if !bytes.Equal(loaded[:], zeroHash[:]) {
		t.Fatalf("expected persisted zero root after final delete, got %x", loaded)
	}
}
