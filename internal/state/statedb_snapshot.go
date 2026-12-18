package state

import (
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
)

type prefixScanner interface {
	IterPrefix(prefix []byte, fn func(key, val []byte) error) error
}

// TotalTransparentSupply sums balances across all dirty and persisted accounts
// in the state backend (with dirty entries shadowing persisted records).
func (s *DB) TotalTransparentSupply() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.totalTransparentSupplyLocked()
}

func (s *DB) totalTransparentSupplyLocked() uint64 {
	var total uint64
	seen := make(map[[crypto.AddressSize]byte]struct{}, len(s.dirty))
	for addr, a := range s.dirty {
		seen[addr] = struct{}{}
		total += a.Balance
	}
	if s.trie == nil {
		return total
	}
	if scanner, ok := s.trie.BackendRef().(prefixScanner); ok {
		keyPrefix := []byte("a:")
		_ = scanner.IterPrefix(keyPrefix, func(key, val []byte) error {
			if len(key) != len(keyPrefix)+crypto.AddressSize {
				return nil
			}
			var addr [crypto.AddressSize]byte
			copy(addr[:], key[len(keyPrefix):])
			if _, exists := seen[addr]; exists {
				return nil
			}
			acc := DeserializeAccount(val)
			total += acc.Balance
			return nil
		})
	}
	return total
}

// TotalSupply returns transparent + shielded supply across dirty and persisted state.
func (s *DB) TotalSupply() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.totalTransparentSupplyLocked() + s.shieldedPool
}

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
		storageBaseRoot:  make(map[[crypto.AddressSize]byte][crypto.HashSize]byte, len(s.storageBaseRoot)),
		rawTrieLeaves:    make(map[[crypto.HashSize]byte][crypto.HashSize]byte, len(s.rawTrieLeaves)),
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
	for k, root := range s.storageBaseRoot {
		snap.storageBaseRoot[k] = root
	}
	for k, v := range s.rawTrieLeaves {
		snap.rawTrieLeaves[k] = v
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
	// Stage snapshot copies before locking s so concurrent A.Apply(B)/B.Apply(A) cannot AB-BA deadlock.
	snap.mu.RLock()
	trieBackend := snap.trie.BackendRef()
	trieRoot := snap.trie.Root()
	nextDirty := make(map[[crypto.AddressSize]byte]*Account, len(snap.dirty))
	for k, v := range snap.dirty {
		nextDirty[k] = v.Clone()
	}
	nextStorage := make(map[[crypto.AddressSize]byte]map[uint32]uint64, len(snap.dirtyStorage))
	for k, storageMap := range snap.dirtyStorage {
		newMap := make(map[uint32]uint64, len(storageMap))
		for slot, val := range storageMap {
			newMap[slot] = val
		}
		nextStorage[k] = newMap
	}
	nextBaseRoots := make(map[[crypto.AddressSize]byte][crypto.HashSize]byte, len(snap.storageBaseRoot))
	for k, root := range snap.storageBaseRoot {
		nextBaseRoots[k] = root
	}
	nextRawLeaves := make(map[[crypto.HashSize]byte][crypto.HashSize]byte, len(snap.rawTrieLeaves))
	for k, v := range snap.rawTrieLeaves {
		nextRawLeaves[k] = v
	}
	nextCodes := make(map[[crypto.HashSize]byte][]byte, len(snap.codes))
	for k, v := range snap.codes {
		cp := make([]byte, len(v))
		copy(cp, v)
		nextCodes[k] = cp
	}
	nextDirtyCodes := make(map[[crypto.HashSize]byte][]byte, len(snap.dirtyCodes))
	for k, v := range snap.dirtyCodes {
		cp := make([]byte, len(v))
		copy(cp, v)
		nextDirtyCodes[k] = cp
	}
	nextPool := snap.shieldedPool
	nextNullifiers := make(map[[32]byte]bool, len(snap.nullifiers))
	for k := range snap.nullifiers {
		nextNullifiers[k] = true
	}
	nextTree := snap.commitmentTree.Clone()
	nextVerifier := snap.shieldedVerifier
	snap.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.trie = mpt.NewWithRoot(trieBackend, trieRoot)
	s.dirty = nextDirty
	s.dirtyStorage = nextStorage
	s.storageBaseRoot = nextBaseRoots
	s.rawTrieLeaves = nextRawLeaves
	s.codes = nextCodes
	s.dirtyCodes = nextDirtyCodes
	s.shieldedPool = nextPool
	s.nullifiers = nextNullifiers
	s.commitmentTree = nextTree
	s.shieldedVerifier = nextVerifier
}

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

// AccountCommitment returns the committed SMT value hash for addr (or zeroHash if absent).
func (s *DB) AccountCommitment(addr [crypto.AddressSize]byte) ([crypto.HashSize]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.trie == nil {
		return crypto.ZeroHash, nil
	}
	return s.trie.Get(addr)
}

// CollectTrieWitnessNodes exports minimal SMT witness nodes needed to authenticate addr paths.
func (s *DB) CollectTrieWitnessNodes(addrs ...[crypto.AddressSize]byte) ([][]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.trie == nil {
		return nil, nil
	}
	return s.trie.CollectWitnessNodes(addrs...)
}
