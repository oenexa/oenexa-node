// Package state provides the OENEXA world-state database.
//
// # Architecture
//
// StateDB is the single source of truth for all on-chain account balances,
// nonces, contract code, and shielded pool data during block execution.
//
// ## Storage Engine (Sparse Merkle Trie)
//
// Internally the DB uses a Sparse Merkle Trie (mpt.Trie) for persistent,
// cryptographically-committed account state. Accounts are NOT stored in a
// flat Go map. Instead:
//
//   - SetAccount / Credit write into a write-ahead dirty map (in-memory,
//     O(1)). This buffers all changes for the current block.
//   - GetAccount reads from the dirty map first (cache hit = O(1)), then
//     falls back to the SMT which looks up the node in LevelDB (O(log N)).
//   - CommitRoot flushes all dirty accounts into the SMT (O(dirty × log N)),
//     calls Commit() to atomically persist nodes to disk, and returns the
//     new trie root. This replaces the old O(N log N) sort-all approach.
//
// ## Shielded Pool
//
// The shielded pool balance and nullifier set are stored in the same DB
// struct as ordinary fields and are mixed into the state root alongside the
// SMT root.
//
// ## Snapshots
//
// Snapshot() copies the dirty map and records the current trie root — it
// does NOT copy the full LevelDB. Apply() merges a snapshot's dirty map back
// into the live state. This keeps rollback cheap (O(dirty)) rather than
// O(N_total).
package state

import (
	"encoding/binary"
	"math"
	"sort"
	"sync"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
	"github.com/oenexa/oenexa/internal/shielded"
)

// ShieldedProofVerifier validates zero-knowledge / spend proofs for shielded pool transactions.
// When nil (production default until an audited ZK prover/verifier is activated), shielded
// pool deposits and withdrawals fail closed.
type ShieldedProofVerifier func(st *DB, tx *core.Transaction) error

// ─────────────────────────────────────────────────────────────────────────────
// DB
// ─────────────────────────────────────────────────────────────────────────────

// DB is the OENEXA world-state database.
//
// All public methods are safe for concurrent use by multiple goroutines.
type DB struct {
	mu sync.RWMutex

	// trie is the persistent Sparse Merkle Trie that backs the account state.
	// For in-memory/test usage (NewStateDB) it runs on an in-memory backend.
	// For production usage (NewStateDBWithTrie) it is backed by LevelDB.
	trie *mpt.Trie

	// dirty is the write-ahead buffer: accounts modified in the current block
	dirty map[[crypto.AddressSize]byte]*Account

	// dirtyStorage is the write-ahead buffer for contract storage slots.
	// ContractAddr -> Slot -> Value
	dirtyStorage    map[[crypto.AddressSize]byte]map[uint32]uint64
	storageBaseRoot map[[crypto.AddressSize]byte][crypto.HashSize]byte
	rawTrieLeaves   map[[crypto.HashSize]byte][crypto.HashSize]byte

	// codes caches deployed WASM bytecode in memory (codeHash -> raw bytes),
	// and dirtyCodes tracks uncommitted bytecode blobs for persistence.
	codes      map[[crypto.HashSize]byte][]byte
	dirtyCodes map[[crypto.HashSize]byte][]byte

	// shieldedPool is the total nano-ONXC value locked in the shielded pool.
	shieldedPool uint64

	// nullifiers is the set of already-spent note nullifiers.
	nullifiers map[[32]byte]bool

	// commitmentTree accumulates shielded note commitments.
	commitmentTree *shielded.NoteCommitmentTree

	// shieldedVerifier gates TxShield/TxUnshield/TxShieldedTransfer (nil => disabled / fail-closed).
	shieldedVerifier ShieldedProofVerifier
}

// SetShieldedVerifier attaches or clears the shielded proof verification hook.
func (s *DB) SetShieldedVerifier(v ShieldedProofVerifier) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shieldedVerifier = v
}

// ShieldedVerifier returns the active shielded proof verification hook (nil if disabled).
func (s *DB) ShieldedVerifier() ShieldedProofVerifier {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.shieldedVerifier
}

// ─────────────────────────────────────────────────────────────────────────────
// Constructors
// ─────────────────────────────────────────────────────────────────────────────

// NewStateDB creates a fully in-memory StateDB suitable for unit tests and
// genesis block construction. No data is persisted to disk.
func NewStateDB() *DB {
	return &DB{
		trie:            mpt.New(nil), // nil backend → pure in-memory map
		dirty:           make(map[[crypto.AddressSize]byte]*Account),
		dirtyStorage:    make(map[[crypto.AddressSize]byte]map[uint32]uint64),
		storageBaseRoot: make(map[[crypto.AddressSize]byte][crypto.HashSize]byte),
		codes:           make(map[[crypto.HashSize]byte][]byte),
		dirtyCodes:      make(map[[crypto.HashSize]byte][]byte),
		nullifiers:      make(map[[32]byte]bool),
		commitmentTree:  shielded.NewNoteCommitmentTree(),
	}
}

// NewStateDBWithTrie creates a StateDB backed by an existing mpt.Trie.
// Use this constructor when loading state from a persistent LevelDB-backed
// trie (i.e. on node startup after the first block).
//
//	root, _ := mpt.LoadRoot(backend)
//	trie    := mpt.NewWithRoot(backend, root)
//	stateDB := state.NewStateDBWithTrie(trie)
func NewStateDBWithTrie(t *mpt.Trie) *DB {
	return &DB{
		trie:            t,
		dirty:           make(map[[crypto.AddressSize]byte]*Account),
		dirtyStorage:    make(map[[crypto.AddressSize]byte]map[uint32]uint64),
		storageBaseRoot: make(map[[crypto.AddressSize]byte][crypto.HashSize]byte),
		codes:           make(map[[crypto.HashSize]byte][]byte),
		dirtyCodes:      make(map[[crypto.HashSize]byte][]byte),
		nullifiers:      make(map[[32]byte]bool),
		commitmentTree:  shielded.NewNoteCommitmentTree(),
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Account accessors
// ─────────────────────────────────────────────────────────────────────────────

// GetAccount returns the account for the given address.
//
// Read path (fast → slow):
//  1. dirty map  — O(1) hash lookup, no trie traversal.
//  2. mpt.Trie   — O(log 160) descent through committed trie nodes.
//  3. absent     — returns a zero Account (new address).
func (s *DB) GetAccount(addr [crypto.AddressSize]byte) *Account {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// 1. Dirty cache hit.
	if a, ok := s.dirty[addr]; ok {
		return a.Clone()
	}

	// 2. Committed trie lookup.
	valHash, err := s.trie.Get(addr)
	if err != nil || valHash == mpt.ZeroHashOf() {
		return &Account{} // absent
	}

	// 3. Hydrate from flat AccountDB backend.
	backend := s.trie.BackendRef()
	if backend != nil {
		const prefix = "acct:"
		flatKey := make([]byte, len(prefix)+len(valHash))
		copy(flatKey, prefix)
		copy(flatKey[len(prefix):], valHash[:])
		data, err := backend.Get(flatKey)
		if err == nil && len(data) > 0 {
			return DeserializeAccount(data)
		}
	}

	// Fallback to empty if missing from DB (should only happen in tests)
	return &Account{}
}

// SetAccount stores the account for the given address into the dirty buffer.
// The dirty entry will be flushed into the persistent SMT on the next
// CommitRoot() call.
func (s *DB) SetAccount(addr [crypto.AddressSize]byte, acc *Account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty[addr] = acc.Clone()
}

// SetCode records contract WASM bytecode under its content hash for execution & persistence.
func (s *DB) SetCode(codeHash [crypto.HashSize]byte, code []byte) {
	if s == nil || len(code) == 0 {
		return
	}
	cp := make([]byte, len(code))
	copy(cp, code)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.codes == nil {
		s.codes = make(map[[crypto.HashSize]byte][]byte)
	}
	if s.dirtyCodes == nil {
		s.dirtyCodes = make(map[[crypto.HashSize]byte][]byte)
	}
	s.codes[codeHash] = cp
	s.dirtyCodes[codeHash] = cp
}

// GetCode retrieves contract WASM bytecode by codeHash from cache or persistent backend.
func (s *DB) GetCode(codeHash [crypto.HashSize]byte) []byte {
	if s == nil || codeHash == crypto.ZeroHash {
		return nil
	}
	s.mu.RLock()
	if code, ok := s.codes[codeHash]; ok {
		cp := make([]byte, len(code))
		copy(cp, code)
		s.mu.RUnlock()
		return cp
	}
	backend := s.trie.BackendRef()
	s.mu.RUnlock()

	if backend != nil {
		codeKey := make([]byte, 5+crypto.HashSize)
		copy(codeKey, "code:")
		copy(codeKey[5:], codeHash[:])
		if data, err := backend.Get(codeKey); err == nil && len(data) > 0 {
			cp := make([]byte, len(data))
			copy(cp, data)
			return cp
		}
	}
	return nil
}

// ForEachDirtyCode invokes fn for every newly deployed WASM bytecode blob.
func (s *DB) ForEachDirtyCode(fn func(codeHash [crypto.HashSize]byte, code []byte)) {
	if s == nil {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for h, code := range s.dirtyCodes {
		cp := make([]byte, len(code))
		copy(cp, code)
		fn(h, cp)
	}
}

// ComputeStorageRoot deterministically folds dirty storage slot updates onto prevRoot.
func ComputeStorageRoot(prevRoot [crypto.HashSize]byte, slots map[uint32]uint64) [crypto.HashSize]byte {
	if len(slots) == 0 {
		return prevRoot
	}
	keys := make([]uint32, 0, len(slots))
	for k := range slots {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	parts := make([][]byte, 0, 2+len(keys))
	parts = append(parts, []byte("OENEXA_STORAGE_ROOT_V1:"), prevRoot[:])
	for _, slot := range keys {
		var rec [12]byte
		binary.BigEndian.PutUint32(rec[0:4], slot)
		binary.BigEndian.PutUint64(rec[4:12], slots[slot])
		parts = append(parts, rec[:])
	}
	return crypto.HashMany(parts...)
}

// GetBalance returns the ONXC balance of an address (in nano-ONXC).
func (s *DB) GetBalance(addr [crypto.AddressSize]byte) uint64 {
	return s.GetAccount(addr).Balance
}

// GetNonce returns the nonce of an address.
func (s *DB) GetNonce(addr [crypto.AddressSize]byte) uint64 {
	return s.GetAccount(addr).Nonce
}

// Credit adds amount to the balance of addr (used for block rewards and
// validator tips). Hydrates from committed trie/backend if not in dirty cache.
func (s *DB) Credit(addr [crypto.AddressSize]byte, amount uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var acc *Account
	if existing, ok := s.dirty[addr]; ok {
		acc = existing.Clone()
	} else {
		acc = &Account{}
		if valHash, err := s.trie.Get(addr); err == nil && valHash != mpt.ZeroHashOf() {
			if backend := s.trie.BackendRef(); backend != nil {
				flatKey := append([]byte("acct:"), valHash[:]...)
				if data, err := backend.Get(flatKey); err == nil && len(data) > 0 {
					acc = DeserializeAccount(data)
				}
			}
		}
	}
	if math.MaxUint64-acc.Balance < amount {
		acc.Balance = math.MaxUint64
	} else {
		acc.Balance += amount
	}
	s.dirty[addr] = acc
}

// ─────────────────────────────────────────────────────────────────────────────
// CommitRoot — the key upgrade: O(dirty × log N) instead of O(N log N)
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Shielded pool
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Nullifier set
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Note commitment tree
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Supply inspection
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Snapshot / Apply — cheap rollback using copy-on-write dirty map
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Utility
// ─────────────────────────────────────────────────────────────────────────────

// ImportRawTrieLeaf stages a pre-validated MPT key/value leaf during verified state-snapshot
// hydration so PreviewRoot, CommitRoot, and StateStore.SaveState fold it deterministically.
func (s *DB) ImportRawTrieLeaf(key, valHash [crypto.HashSize]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rawTrieLeaves == nil {
		s.rawTrieLeaves = make(map[[crypto.HashSize]byte][crypto.HashSize]byte)
	}
	s.rawTrieLeaves[key] = valHash
	return nil
}

// ForEachRawTrieLeaf iterates all staged raw trie leaves from verified snapshot hydration.
func (s *DB) ForEachRawTrieLeaf(fn func(key, valHash [crypto.HashSize]byte)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for k, v := range s.rawTrieLeaves {
		fn(k, v)
	}
}
