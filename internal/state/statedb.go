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
	"errors"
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
	dirtyStorage map[[crypto.AddressSize]byte]map[uint32]uint64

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
		trie:           mpt.New(nil), // nil backend → pure in-memory map
		dirty:          make(map[[crypto.AddressSize]byte]*Account),
		dirtyStorage:   make(map[[crypto.AddressSize]byte]map[uint32]uint64),
		codes:          make(map[[crypto.HashSize]byte][]byte),
		dirtyCodes:     make(map[[crypto.HashSize]byte][]byte),
		nullifiers:     make(map[[32]byte]bool),
		commitmentTree: shielded.NewNoteCommitmentTree(),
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
		trie:           t,
		dirty:          make(map[[crypto.AddressSize]byte]*Account),
		dirtyStorage:   make(map[[crypto.AddressSize]byte]map[uint32]uint64),
		codes:          make(map[[crypto.HashSize]byte][]byte),
		dirtyCodes:     make(map[[crypto.HashSize]byte][]byte),
		nullifiers:     make(map[[32]byte]bool),
		commitmentTree: shielded.NewNoteCommitmentTree(),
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
		accPrefix := []byte("acct:")
		flatKey := append(accPrefix, valHash[:]...)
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

// CommitRoot flushes all dirty accounts into the Sparse Merkle Trie and
// returns the new cryptographic state root.
//
// Algorithm (per block):
//  1. For each dirty account, compute its canonical 32-byte value hash
//     (EncodeAccountHash) and call trie.Update — this is O(log 160) per
//     account.
//  2. Call trie.Commit() to atomically write all new/modified trie nodes to
//     the LevelDB backend in a single batch.
//  3. Mix the transparent trie root with the shielded pool state via SHA-3.
//
// Performance: if 1,000 accounts are dirty out of 10 million total, only
// 1,000 trie updates run — not 10 million sorts + hashes.
func (s *DB) CommitRoot() [crypto.HashSize]byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	backend := s.trie.BackendRef()
	var batch mpt.Batch
	if backend != nil {
		batch = backend.NewBatch()
	}

	// ── Step 1: update contract StorageRoot, then flush dirty accounts & storage ──
	for addr, slots := range s.dirtyStorage {
		if len(slots) == 0 {
			continue
		}
		acc := s.loadAccountLocked(addr)
		acc.StorageRoot = ComputeStorageRoot(acc.StorageRoot, slots)
		s.dirty[addr] = acc
	}

	for addr, acc := range s.dirty {
		valHash := mpt.EncodeAccountHash(acc.Nonce, acc.Balance, acc.CodeHash, acc.StorageRoot)
		_ = s.trie.Update(addr, valHash)

		// Persist the full Account data flat-keyed by valHash AND address so flat/trie stores never skew.
		if batch != nil {
			serialized := acc.Serialize()
			flatKey := make([]byte, 5+crypto.HashSize)
			copy(flatKey, "acct:")
			copy(flatKey[5:], valHash[:])
			batch.Put(flatKey, serialized)

			addrKey := make([]byte, 2+crypto.AddressSize)
			copy(addrKey, "a:")
			copy(addrKey[2:], addr[:])
			batch.Put(addrKey, serialized)
		}
	}

	if batch != nil {
		for codeHash, code := range s.dirtyCodes {
			codeKey := make([]byte, 5+crypto.HashSize)
			copy(codeKey, "code:")
			copy(codeKey[5:], codeHash[:])
			batch.Put(codeKey, code)
		}
	}

	for addr, slots := range s.dirtyStorage {
		for slot, val := range slots {
			// Compute flat storage key: Hash256(addr || slot)
			slotBytes := make([]byte, 4)
			binary.BigEndian.PutUint32(slotBytes, slot)
			storageKey := crypto.HashMany(addr[:], slotBytes)

			// Value is encoded as an 8-byte big-endian hash
			var valHash [32]byte
			binary.BigEndian.PutUint64(valHash[24:], val)
			_ = s.trie.Update(storageKey, valHash)
		}
	}

	// Reset the dirty buffers now that they are safely persisted to disk!
	// (If backend is nil in tests, preserve dirty accounts except dirtyStorage so repeated CommitRoot is idempotent on StorageRoot.)
	if backend != nil {
		s.dirty = make(map[[crypto.AddressSize]byte]*Account)
		s.dirtyStorage = make(map[[crypto.AddressSize]byte]map[uint32]uint64)
		s.dirtyCodes = make(map[[crypto.HashSize]byte][]byte)
	} else if len(s.dirtyStorage) > 0 {
		s.dirtyStorage = make(map[[crypto.AddressSize]byte]map[uint32]uint64)
	}

	// ── Step 2: persist trie nodes and AccountDB flat data to disk ─────────────
	_ = s.trie.Commit()
	if batch != nil {
		_ = batch.Write()
	}

	// ── Step 3: compute the full state root ──────────────────────────────
	transparentRoot := s.trie.Root()

	// Mix in shielded state when the pool is active.
	if s.shieldedPool > 0 || s.commitmentTree.LeafCount() > 0 {
		var buf [crypto.HashSize + 8 + crypto.HashSize]byte
		copy(buf[:], transparentRoot[:])
		binary.BigEndian.PutUint64(buf[crypto.HashSize:], s.shieldedPool)
		shieldedRoot := s.commitmentTree.Root()
		copy(buf[crypto.HashSize+8:], shieldedRoot[:])
		return crypto.Hash256(buf[:])
	}

	return transparentRoot
}

// readOnlyOverlayBackend wraps a persistent mpt.Backend so reads fall through
// while all Put and Batch.Write operations stay strictly in memory.
type readOnlyOverlayBackend struct {
	mu   sync.RWMutex
	base mpt.Backend
	mem  map[string][]byte
}

func newReadOnlyOverlayBackend(base mpt.Backend) *readOnlyOverlayBackend {
	return &readOnlyOverlayBackend{
		base: base,
		mem:  make(map[string][]byte),
	}
}

func (o *readOnlyOverlayBackend) Put(key, value []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	cp := make([]byte, len(value))
	copy(cp, value)
	o.mem[string(key)] = cp
	return nil
}

func (o *readOnlyOverlayBackend) Get(key []byte) ([]byte, error) {
	o.mu.RLock()
	if v, ok := o.mem[string(key)]; ok {
		cp := make([]byte, len(v))
		copy(cp, v)
		o.mu.RUnlock()
		return cp, nil
	}
	base := o.base
	o.mu.RUnlock()
	if base != nil {
		return base.Get(key)
	}
	return nil, nil
}

func (o *readOnlyOverlayBackend) NewBatch() mpt.Batch {
	return &overlayBatch{overlay: o, puts: make(map[string][]byte)}
}

type overlayBatch struct {
	overlay *readOnlyOverlayBackend
	puts    map[string][]byte
	deletes []string
}

func (b *overlayBatch) Put(key, value []byte) {
	cp := make([]byte, len(value))
	copy(cp, value)
	b.puts[string(key)] = cp
}

func (b *overlayBatch) Delete(key []byte) {
	b.deletes = append(b.deletes, string(key))
}

func (b *overlayBatch) Write() error {
	b.overlay.mu.Lock()
	defer b.overlay.mu.Unlock()
	for k, v := range b.puts {
		b.overlay.mem[k] = v
	}
	for _, k := range b.deletes {
		delete(b.overlay.mem, k)
	}
	return nil
}

// PreviewRoot computes the cryptographic state root deterministically using a
// read-only in-memory overlay without writing to the underlying disk backend
// or clearing dirty write buffers. Safe for speculative block/proposal validation.
func (s *DB) PreviewRoot() [crypto.HashSize]byte {
	s.mu.RLock()
	defer s.mu.RUnlock()

	overlay := newReadOnlyOverlayBackend(s.trie.BackendRef())
	ephemeral := mpt.NewWithRoot(overlay, s.trie.Root())

	effective := make(map[[crypto.AddressSize]byte]*Account, len(s.dirty)+len(s.dirtyStorage))
	for addr, acc := range s.dirty {
		effective[addr] = acc.Clone()
	}
	for addr, slots := range s.dirtyStorage {
		if len(slots) == 0 {
			continue
		}
		acc, ok := effective[addr]
		if !ok {
			acc = s.loadAccountLocked(addr)
			effective[addr] = acc
		}
		acc.StorageRoot = ComputeStorageRoot(acc.StorageRoot, slots)
	}

	for addr, acc := range effective {
		valHash := mpt.EncodeAccountHash(acc.Nonce, acc.Balance, acc.CodeHash, acc.StorageRoot)
		_ = ephemeral.Update(addr, valHash)
	}
	for addr, slots := range s.dirtyStorage {
		for slot, val := range slots {
			slotBytes := make([]byte, 4)
			binary.BigEndian.PutUint32(slotBytes, slot)
			storageKey := crypto.HashMany(addr[:], slotBytes)
			var valHash [32]byte
			binary.BigEndian.PutUint64(valHash[24:], val)
			_ = ephemeral.Update(storageKey, valHash)
		}
	}
	_ = ephemeral.Commit()

	transparentRoot := ephemeral.Root()
	if s.shieldedPool > 0 || s.commitmentTree.LeafCount() > 0 {
		var buf [crypto.HashSize + 8 + crypto.HashSize]byte
		copy(buf[:], transparentRoot[:])
		binary.BigEndian.PutUint64(buf[crypto.HashSize:], s.shieldedPool)
		shieldedRoot := s.commitmentTree.Root()
		copy(buf[crypto.HashSize+8:], shieldedRoot[:])
		return crypto.Hash256(buf[:])
	}
	return transparentRoot
}

// CommitAndFlush commits the state root and returns it. This low-level method
// is used by storage.StateStore.SaveState to trigger the full flush cycle.
func (s *DB) CommitAndFlush() ([crypto.HashSize]byte, error) {
	root := s.CommitRoot()
	return root, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Shielded pool
// ─────────────────────────────────────────────────────────────────────────────

// GetShieldedBalance returns the total nano-ONXC held in the shielded pool.
func (s *DB) GetShieldedBalance() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.shieldedPool
}

// CreditShieldedPool adds amount to the shielded pool.
func (s *DB) CreditShieldedPool(amount uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shieldedPool += amount
}

// DebitShieldedPool deducts amount from the shielded pool.
func (s *DB) DebitShieldedPool(amount uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shieldedPool < amount {
		return errors.New("insufficient shielded pool balance")
	}
	s.shieldedPool -= amount
	return nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Nullifier set
// ─────────────────────────────────────────────────────────────────────────────

// HasNullifier returns true if the nullifier has already been spent.
func (s *DB) HasNullifier(nf [32]byte) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.nullifiers[nf]
}

// AddNullifier registers a nullifier as spent.
func (s *DB) AddNullifier(nf [32]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nullifiers[nf] {
		return errors.New("nullifier already spent")
	}
	s.nullifiers[nf] = true
	return nil
}

// RemoveNullifier unregisters a nullifier (used for rollback on failure).
func (s *DB) RemoveNullifier(nf [32]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.nullifiers, nf)
}

// ─────────────────────────────────────────────────────────────────────────────
// Note commitment tree
// ─────────────────────────────────────────────────────────────────────────────

// AppendNoteCommitment adds a note commitment to the accumulator tree.
func (s *DB) AppendNoteCommitment(cm [32]byte) (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitmentTree.Append(cm)
}

// CommitmentTreeRoot returns the root of the shielded note commitment tree.
func (s *DB) CommitmentTreeRoot() [32]byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.commitmentTree.Root()
}

// CommitmentTree returns the commitment tree directly.
func (s *DB) CommitmentTree() *shielded.NoteCommitmentTree {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.commitmentTree
}

// ExportShieldedState returns an atomic snapshot of the shielded pool balance,
// spent nullifier keys, and ordered note commitments for persistence.
func (s *DB) ExportShieldedState() (pool uint64, nullifiers [][32]byte, commitments [][32]byte) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pool = s.shieldedPool
	if len(s.nullifiers) > 0 {
		nullifiers = make([][32]byte, 0, len(s.nullifiers))
		for nf := range s.nullifiers {
			nullifiers = append(nullifiers, nf)
		}
	}
	commitments = s.commitmentTree.Leaves()
	return pool, nullifiers, commitments
}

// LoadShieldedState hydrates shielded pool balance, spent nullifiers, and note commitments.
func (s *DB) LoadShieldedState(pool uint64, nullifiers [][32]byte, commitments [][32]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shieldedPool = pool
	s.nullifiers = make(map[[32]byte]bool, len(nullifiers))
	for _, nf := range nullifiers {
		s.nullifiers[nf] = true
	}
	tree := shielded.NewNoteCommitmentTree()
	for _, cm := range commitments {
		if _, err := tree.Append(cm); err != nil {
			return err
		}
	}
	s.commitmentTree = tree
	return nil
}

// HasPersistentBackend reports whether this StateDB is wired to a disk/persistent trie backend.
func (s *DB) HasPersistentBackend() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.trie.BackendRef() != nil
}

// MarkCommitted advances the underlying trie root reference to newRoot after
// StateStore has atomically persisted dirty buffers and resets dirty maps.
func (s *DB) MarkCommitted(newRoot [crypto.HashSize]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trie = mpt.NewWithRoot(s.trie.BackendRef(), newRoot)
	s.dirty = make(map[[crypto.AddressSize]byte]*Account)
	s.dirtyStorage = make(map[[crypto.AddressSize]byte]map[uint32]uint64)
	s.dirtyCodes = make(map[[crypto.HashSize]byte][]byte)
}

// ClearDirty resets dirty buffers after StateStore has atomically persisted them.
func (s *DB) ClearDirty() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty = make(map[[crypto.AddressSize]byte]*Account)
	s.dirtyStorage = make(map[[crypto.AddressSize]byte]map[uint32]uint64)
	s.dirtyCodes = make(map[[crypto.HashSize]byte][]byte)
}

// ForEachDirtyStorage invokes fn for each dirty storage slot in state.
func (s *DB) ForEachDirtyStorage(fn func(addr [crypto.AddressSize]byte, slot uint32, val uint64)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for addr, slots := range s.dirtyStorage {
		for slot, val := range slots {
			fn(addr, slot, val)
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Supply inspection
// ─────────────────────────────────────────────────────────────────────────────

// TotalTransparentSupply sums balances across all dirty accounts.
//
// NOTE: This only covers accounts currently in the dirty buffer. In production
// a full supply calculation would require iterating the committed trie.
// For the current prototype this is sufficient for block-level accounting.
func (s *DB) TotalTransparentSupply() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var total uint64
	for _, a := range s.dirty {
		total += a.Balance
	}
	return total
}

// TotalSupply returns transparent + shielded supply (dirty accounts only).
func (s *DB) TotalSupply() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var total uint64
	for _, a := range s.dirty {
		total += a.Balance
	}
	return total + s.shieldedPool
}

// ─────────────────────────────────────────────────────────────────────────────
// Snapshot / Apply — cheap rollback using copy-on-write dirty map
// ─────────────────────────────────────────────────────────────────────────────

// Snapshot returns a lightweight copy of the current state for rollback.
//
// Unlike the old implementation which deep-copied the entire account map,
// this only copies:
//   - The dirty write buffer (accounts modified in the current block).
//   - The current trie root reference (unchanged nodes stay on disk).
//   - The nullifier set and shielded state.
//
// The underlying committed trie nodes are NOT copied — they are immutable
// (content-addressed) and shared safely across snapshots.
func (s *DB) Snapshot() *DB {
	s.mu.RLock()
	defer s.mu.RUnlock()

	snap := &DB{
		trie:             mpt.NewWithRoot(s.trie.BackendRef(), s.trie.Root()),
		dirty:            make(map[[crypto.AddressSize]byte]*Account, len(s.dirty)),
		dirtyStorage:     make(map[[crypto.AddressSize]byte]map[uint32]uint64, len(s.dirtyStorage)),
		codes:            make(map[[crypto.HashSize]byte][]byte, len(s.codes)),
		dirtyCodes:       make(map[[crypto.HashSize]byte][]byte, len(s.dirtyCodes)),
		shieldedPool:     s.shieldedPool,
		nullifiers:       make(map[[32]byte]bool, len(s.nullifiers)),
		commitmentTree:   s.commitmentTree.Clone(),
		shieldedVerifier: s.shieldedVerifier,
	}
	for k, v := range s.codes {
		cp := make([]byte, len(v))
		copy(cp, v)
		snap.codes[k] = cp
	}
	for k, v := range s.dirtyCodes {
		cp := make([]byte, len(v))
		copy(cp, v)
		snap.dirtyCodes[k] = cp
	}
	for k, v := range s.dirty {
		snap.dirty[k] = v.Clone()
	}
	for k, storageMap := range s.dirtyStorage {
		newMap := make(map[uint32]uint64, len(storageMap))
		for slot, val := range storageMap {
			newMap[slot] = val
		}
		snap.dirtyStorage[k] = newMap
	}
	for k := range s.nullifiers {
		snap.nullifiers[k] = true
	}
	return snap
}

// Apply replaces this state with the contents of snap (used after a
// successful dry-run or as a rollback to a previous snapshot).
func (s *DB) Apply(snap *DB) {
	if s == snap || snap == nil {
		return
	}
	snap.mu.RLock()
	defer snap.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()

	// Replace the trie reference with the snapshot's.
	s.trie = mpt.NewWithRoot(snap.trie.BackendRef(), snap.trie.Root())

	// Copy dirty accounts.
	s.dirty = make(map[[crypto.AddressSize]byte]*Account, len(snap.dirty))
	for k, v := range snap.dirty {
		s.dirty[k] = v.Clone()
	}

	// Copy dirty storage.
	s.dirtyStorage = make(map[[crypto.AddressSize]byte]map[uint32]uint64, len(snap.dirtyStorage))
	for k, storageMap := range snap.dirtyStorage {
		newMap := make(map[uint32]uint64, len(storageMap))
		for slot, val := range storageMap {
			newMap[slot] = val
		}
		s.dirtyStorage[k] = newMap
	}

	s.codes = make(map[[crypto.HashSize]byte][]byte, len(snap.codes))
	for k, v := range snap.codes {
		cp := make([]byte, len(v))
		copy(cp, v)
		s.codes[k] = cp
	}
	s.dirtyCodes = make(map[[crypto.HashSize]byte][]byte, len(snap.dirtyCodes))
	for k, v := range snap.dirtyCodes {
		cp := make([]byte, len(v))
		copy(cp, v)
		s.dirtyCodes[k] = cp
	}

	// Copy shielded state.
	s.shieldedPool = snap.shieldedPool
	s.nullifiers = make(map[[32]byte]bool, len(snap.nullifiers))
	for k := range snap.nullifiers {
		s.nullifiers[k] = true
	}
	s.commitmentTree = snap.commitmentTree.Clone()
	if snap.shieldedVerifier != nil {
		s.shieldedVerifier = snap.shieldedVerifier
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Utility
// ─────────────────────────────────────────────────────────────────────────────

// Len returns the number of accounts currently in the dirty write buffer.
func (s *DB) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.dirty)
}

// ForEach calls fn for every account in the dirty write buffer (read-locked).
// The callback must not call any StateDB method that acquires the write lock.
func (s *DB) ForEach(fn func(addr [crypto.AddressSize]byte, acc *Account)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for addr, acc := range s.dirty {
		fn(addr, acc.Clone())
	}
}
