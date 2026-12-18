package state

import (
	"encoding/binary"
	"strings"
	"sync"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
)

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

	persistent := s.trie.IsPersistent()
	backend := s.trie.BackendRef()
	var batch mpt.Batch
	if persistent && backend != nil {
		batch = backend.NewBatch()
	}

	// ── Step 1: update contract StorageRoot, then flush dirty accounts & storage ──
	for addr, slots := range s.dirtyStorage {
		if len(slots) == 0 {
			continue
		}
		acc := s.loadAccountLocked(addr)
		baseRoot := acc.StorageRoot
		if b, ok := s.storageBaseRoot[addr]; ok {
			baseRoot = b
		} else {
			if s.storageBaseRoot == nil {
				s.storageBaseRoot = make(map[[crypto.AddressSize]byte][crypto.HashSize]byte)
			}
			s.storageBaseRoot[addr] = baseRoot
		}
		acc.StorageRoot = ComputeStorageRoot(baseRoot, slots)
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
	for leafKey, valHash := range s.rawTrieLeaves {
		_ = s.trie.Update(leafKey, valHash)
	}

	// ── Step 2: atomically persist trie nodes, root, and flat AccountDB data ─
	if batch != nil {
		s.trie.StageCommit(batch)
		if err := batch.Write(); err == nil {
			s.trie.MarkClean()
			s.dirty = make(map[[crypto.AddressSize]byte]*Account)
			s.dirtyStorage = make(map[[crypto.AddressSize]byte]map[uint32]uint64)
			s.storageBaseRoot = make(map[[crypto.AddressSize]byte][crypto.HashSize]byte)
			s.rawTrieLeaves = nil
			s.dirtyCodes = make(map[[crypto.HashSize]byte][]byte)
		}
	} else {
		_ = s.trie.Commit()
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

func (o *readOnlyOverlayBackend) IterPrefix(prefix []byte, fn func(key, val []byte) error) error {
	p := string(prefix)
	type kv struct{ k, v []byte }
	o.mu.RLock()
	items := make([]kv, 0, len(o.mem))
	seen := make(map[string]struct{}, len(o.mem))
	for k, v := range o.mem {
		if !strings.HasPrefix(k, p) {
			continue
		}
		seen[k] = struct{}{}
		vv := make([]byte, len(v))
		copy(vv, v)
		items = append(items, kv{[]byte(k), vv})
	}
	base := o.base
	o.mu.RUnlock()
	for _, it := range items {
		if err := fn(it.k, it.v); err != nil {
			return err
		}
	}
	if scanner, ok := base.(prefixScanner); ok {
		return scanner.IterPrefix(prefix, func(key, val []byte) error {
			if _, exists := seen[string(key)]; exists {
				return nil
			}
			return fn(key, val)
		})
	}
	return nil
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
		baseRoot := acc.StorageRoot
		if b, ok := s.storageBaseRoot[addr]; ok {
			baseRoot = b
		}
		acc.StorageRoot = ComputeStorageRoot(baseRoot, slots)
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
	for leafKey, valHash := range s.rawTrieLeaves {
		_ = ephemeral.Update(leafKey, valHash)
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

// HasPersistentBackend reports whether this StateDB is wired to a disk/persistent trie backend.
func (s *DB) HasPersistentBackend() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.trie.IsPersistent()
}

// MarkCommitted advances the underlying trie root reference to newRoot after
// StateStore has atomically persisted dirty buffers and resets dirty maps.
func (s *DB) MarkCommitted(newRoot [crypto.HashSize]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trie = mpt.NewWithRoot(s.trie.BackendRef(), newRoot)
	s.dirty = make(map[[crypto.AddressSize]byte]*Account)
	s.dirtyStorage = make(map[[crypto.AddressSize]byte]map[uint32]uint64)
	s.storageBaseRoot = make(map[[crypto.AddressSize]byte][crypto.HashSize]byte)
	s.rawTrieLeaves = nil
	s.dirtyCodes = make(map[[crypto.HashSize]byte][]byte)
}

// ClearDirty resets dirty buffers after StateStore has atomically persisted them.
func (s *DB) ClearDirty() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty = make(map[[crypto.AddressSize]byte]*Account)
	s.dirtyStorage = make(map[[crypto.AddressSize]byte]map[uint32]uint64)
	s.storageBaseRoot = make(map[[crypto.AddressSize]byte][crypto.HashSize]byte)
	s.rawTrieLeaves = nil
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
