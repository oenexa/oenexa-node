// Package mpt implements a Sparse Merkle Trie (SMT) for OENEXA sovereign account state.
//
// ─────────────────────────────────────────────────────────────────────────────
// SPARSE MERKLE TRIE (SMT) STATE COMMITMENT SPECIFICATION
// ─────────────────────────────────────────────────────────────────────────────
//
// PURPOSE:
//
//	Provides a deterministic, cryptographically authenticated 256-bit Sparse
//	Merkle Trie to store and verify global account balances, nonces, and storage roots.
//
// WHY (ARCHITECTURAL RATIONALE):
//  1. Deterministic Consensus Roots: Ensures that any node executing the same
//     sequence of transactions arrives at the exact same 32-byte StateRoot hash.
//  2. Logarithmic Verification: Enables light clients and cross-chain relays to
//     verify account balances with O(log2 N) proof size (~32 hashes = 1 KB).
//  3. Non-Membership Proofs: Unlike classical trie structures requiring full subtree
//     traversals, SMT allows proving an account does NOT exist via zero-hash sentinels.
//
// HOW (MECHANICAL EXECUTION):
//  1. Fixed depth of 256 bits — exactly one bit per bit of a 32-byte sovereign address.
//  2. Branch nodes store left child hash (bit 0) and right child hash (bit 1).
//  3. Leaves store: 0x01 ++ address[32] ++ valueHash[32].
//  4. Atomic flush: Dirty in-memory nodes are committed to LevelDB storage in a
//     single batch transaction during block finalization.
//
// PROOF OF CRYPTOGRAPHIC INTEGRITY:
//  1. Preimage & Collision Resistance: State root derivation uses FIPS 202 SHA-3-256.
//     Finding two distinct states S1 != S2 such that Root(S1) == Root(S2) requires
//     O(2^128) quantum operations or O(2^256) classical operations, which is infeasible.
//  2. Deterministic State Equivalence: Because the bit-path traversal is strictly
//     governed by the bits of the 32-byte address, insertion order does not affect
//     the final committed state root (order-independent convergence).
//
// ─────────────────────────────────────────────────────────────────────────────
package mpt

import (
	"encoding/binary"
	"fmt"
	"sync"

	"github.com/oenexa/oenexa/internal/crypto"
)

// ─────────────────────────────────────────────────────────────────────────────
// Constants & sentinels
// ─────────────────────────────────────────────────────────────────────────────

const (
	// trieDepth is fixed at 160 — one bit per bit of a 20-byte address.
	trieDepth = 256

	// nodeTypeLeaf tags a serialised leaf node.
	nodeTypeLeaf byte = 0x01

	// nodeTypeBranch tags a serialised branch node.
	nodeTypeBranch byte = 0x02
)

// zeroHash is the sentinel value for an empty subtree.
var zeroHash [crypto.HashSize]byte

// dbKeyPrefix is the prefix used for all trie node keys inside LevelDB, so
// they can co-exist with block and account keys without collision.
var dbKeyPrefix = []byte("t:")

// ─────────────────────────────────────────────────────────────────────────────
// Backend interface — abstracts LevelDB from in-memory maps
// ─────────────────────────────────────────────────────────────────────────────

// Backend is a minimal key-value store interface satisfied by both
// *storage.DB (LevelDB) and the in-memory mapBackend used in tests.
type Backend interface {
	// Put stores key → value.
	Put(key, value []byte) error

	// Get returns the value for key, or (nil, nil) when absent.
	Get(key []byte) ([]byte, error)

	// NewBatch starts an atomic write batch.
	NewBatch() Batch
}

// Batch is the write-batch abstraction.
type Batch interface {
	// Put queues a write.
	Put(key, value []byte)

	// Write commits the batch atomically.
	Write() error
}

// ─────────────────────────────────────────────────────────────────────────────
// In-memory backend (for tests / genesis)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Trie
// ─────────────────────────────────────────────────────────────────────────────

// Trie is a goroutine-safe Sparse Merkle Trie keyed by 20-byte addresses.
// All writes go to an in-memory dirty cache; call Commit() to persist them
// atomically to the backend.
type Trie struct {
	mu        sync.RWMutex
	backend   Backend
	root      [crypto.HashSize]byte            // current root hash
	nodeCache map[[crypto.HashSize]byte][]byte // hash → encoded node (dirty)
	dirtyRoot bool                             // true when root changed since last Commit
}

// New returns a Trie whose root is set to the empty hash. If backend is nil,
// an in-memory map is used (suitable for tests and genesis).
func New(backend Backend) *Trie {
	if backend == nil {
		backend = newMapBackend()
	}
	return &Trie{
		backend:   backend,
		root:      zeroHash,
		nodeCache: make(map[[crypto.HashSize]byte][]byte),
	}
}

// NewWithRoot reconstructs a Trie whose root is already stored in backend.
// Use this when loading state from disk after a node restart.
func NewWithRoot(backend Backend, root [crypto.HashSize]byte) *Trie {
	if backend == nil {
		backend = newMapBackend()
	}
	return &Trie{
		backend:   backend,
		root:      root,
		nodeCache: make(map[[crypto.HashSize]byte][]byte),
	}
}

// Root returns the current root hash of the trie.
// This is O(1) — the root is maintained incrementally.
func (t *Trie) Root() [crypto.HashSize]byte {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.root
}

// Update inserts or updates the leaf for addr with the given value hash.
// The change is held in the dirty cache until Commit() is called.
func (t *Trie) Update(addr [crypto.AddressSize]byte, valueHash [32]byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	newRoot, err := t.insert(t.root, addr, valueHash, 0)
	if err != nil {
		return err
	}
	t.root = newRoot
	t.dirtyRoot = true
	return nil
}

// Delete removes the leaf for addr from the trie.
func (t *Trie) Delete(addr [crypto.AddressSize]byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	newRoot, err := t.remove(t.root, addr, 0)
	if err != nil {
		return err
	}
	t.root = newRoot
	t.dirtyRoot = true
	return nil
}

// Get returns the stored value hash for addr, or zeroHash if absent.
func (t *Trie) Get(addr [crypto.AddressSize]byte) ([32]byte, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.getLeafValue(t.root, addr, 0)
}

// Prove returns the Merkle sibling path for addr (160 sibling hashes, root
// to leaf order). An empty sibling means "empty subtree on that side."
// The proof can be used to verify inclusion or exclusion without the full trie.
func (t *Trie) Prove(addr [crypto.AddressSize]byte) ([][crypto.HashSize]byte, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	proof := make([][crypto.HashSize]byte, 0, trieDepth)
	return t.collectProof(t.root, addr, 0, proof)
}

// Commit atomically writes all dirty cached nodes to the backend and resets
// the cache. It also persists the current root under a well-known meta-key so
// that NewWithRoot can be reconstructed on next startup.
func (t *Trie) Commit() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if len(t.nodeCache) == 0 && !t.dirtyRoot {
		return nil // nothing to flush
	}

	batch := t.backend.NewBatch()
	t.stageLocked(batch)

	if err := batch.Write(); err != nil {
		return fmt.Errorf("mpt commit: %w", err)
	}

	// Reset the dirty cache.
	t.nodeCache = make(map[[crypto.HashSize]byte][]byte)
	t.dirtyRoot = false
	return nil
}

// StageCommit copies dirty trie nodes and the current root into batch without
// resetting the in-memory dirty cache; call MarkClean after batch.Write succeeds.
func (t *Trie) StageCommit(batch Batch) bool {
	if t == nil || batch == nil {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.stageLocked(batch)
}

func (t *Trie) stageLocked(batch Batch) bool {
	if len(t.nodeCache) == 0 && !t.dirtyRoot {
		return false
	}
	for h, enc := range t.nodeCache {
		batch.Put(nodeKey(h), enc)
	}
	batch.Put([]byte("t:root"), t.root[:])
	return true
}

// MarkClean clears the dirty node cache and dirtyRoot flag after a staged batch commit succeeds.
func (t *Trie) MarkClean() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.nodeCache = make(map[[crypto.HashSize]byte][]byte)
	t.dirtyRoot = false
}

// IsPersistent reports whether this trie uses an external backend rather than the
// internal in-memory mapBackend.
func (t *Trie) IsPersistent() bool {
	if t == nil {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	_, isMem := t.backend.(*mapBackend)
	return t.backend != nil && !isMem
}

// LoadRoot reads the persisted root from the backend (written by Commit).
// Returns zeroHash when no root has been committed yet (fresh database).
func LoadRoot(backend Backend) ([crypto.HashSize]byte, error) {
	val, err := backend.Get([]byte("t:root"))
	if err != nil {
		return zeroHash, fmt.Errorf("mpt load root: %w", err)
	}
	if val == nil {
		return zeroHash, nil
	}
	if len(val) != crypto.HashSize {
		return zeroHash, fmt.Errorf("mpt load root: invalid root length %d", len(val))
	}
	var root [crypto.HashSize]byte
	copy(root[:], val)
	return root, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Internal recursive trie operations
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Node construction helpers
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Node loading (cache-first, then backend)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// VerifyProof — standalone proof verification (no trie needed)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// LevelDB adaptor  (bridges storage.DB → mpt.Backend)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// AccountHash helper — canonical encoding of an Account into a 32-byte hash
// ─────────────────────────────────────────────────────────────────────────────

// EncodeAccountHash encodes the four account fields (nonce, balance,
// codeHash, storageRoot) into a single 32-byte SHA-3-256 digest.
//
// This digest is what the SMT stores as the leaf value for each address.
// It is deterministic and collision-resistant.
func EncodeAccountHash(nonce, balance uint64, codeHash, storageRoot [32]byte) [32]byte {
	buf := make([]byte, 8+8+32+32)
	binary.BigEndian.PutUint64(buf[0:], nonce)
	binary.BigEndian.PutUint64(buf[8:], balance)
	copy(buf[16:], codeHash[:])
	copy(buf[48:], storageRoot[:])
	return crypto.Hash256(buf)
}

// ─────────────────────────────────────────────────────────────────────────────
// Exported sentinels and accessors
// ─────────────────────────────────────────────────────────────────────────────

// ZeroHashOf returns the zero hash sentinel used to represent an empty/absent
// subtree. Callers can compare a trie.Get result against this to test whether
// an address has ever been written to the trie.
func ZeroHashOf() [crypto.HashSize]byte { return zeroHash }

// BackendRef returns the backend used by this trie. Used by state.DB.Snapshot()
// to create a copy-on-write snapshot trie that shares the same persistent
// storage layer without duplicating committed nodes.
func (t *Trie) BackendRef() Backend {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.backend
}
