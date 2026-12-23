// Package storage provides persistence layers for the OENEXA node.
package storage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/syndtr/goleveldb/leveldb"
)

// levelDBBatch wraps *leveldb.Batch to satisfy mpt.Batch.
type levelDBBatch struct {
	db  *leveldb.DB
	bat *leveldb.Batch
}

func (b *levelDBBatch) Put(key, value []byte) { b.bat.Put(key, value) }
func (b *levelDBBatch) Write() error          { return b.db.Write(b.bat, syncWrite) }

// levelDBBackend wraps *DB to satisfy mpt.Backend.
type levelDBBackend struct{ db *DB }

func (l *levelDBBackend) Put(key, value []byte) error    { return l.db.PutSync(key, value) }
func (l *levelDBBackend) Get(key []byte) ([]byte, error) { return l.db.Get(key) }
func (l *levelDBBackend) NewBatch() mpt.Batch {
	return &levelDBBatch{db: l.db.db, bat: new(leveldb.Batch)}
}
func (l *levelDBBackend) IterPrefix(prefix []byte, fn func(key, val []byte) error) error {
	return l.db.IterPrefix(prefix, fn)
}

var (
	keyPrefixAccount        = []byte("a:")         // "a:" + addr[32] → 80B encoded account
	keyPrefixAccountByHash  = []byte("acct:")      // "acct:" + valHash[32] → 80B encoded account
	keyPrefixCode           = []byte("code:")      // "code:" + codeHash[32] → raw WASM bytecode
	keyShieldedPool         = []byte("s:pool")     // 8-byte uint64 shielded balance
	keyShieldedCommitCount  = []byte("s:cm_count") // 4-byte uint32 count
	keyPrefixShieldedCommit = []byte("s:cm:")      // "s:cm:" + uint32(idx) → 32-byte commitment
	keyPrefixNullifier      = []byte("s:nf:")      // "s:nf:" + 32-byte nullifier → []byte{1}
)

func accountKey(addr [crypto.AddressSize]byte) []byte {
	key := make([]byte, len(keyPrefixAccount)+crypto.AddressSize)
	copy(key, keyPrefixAccount)
	copy(key[len(keyPrefixAccount):], addr[:])
	return key
}

func accountHashKey(valHash [crypto.HashSize]byte) []byte {
	key := make([]byte, len(keyPrefixAccountByHash)+crypto.HashSize)
	copy(key, keyPrefixAccountByHash)
	copy(key[len(keyPrefixAccountByHash):], valHash[:])
	return key
}

func shieldedCommitKey(idx uint32) []byte {
	key := make([]byte, len(keyPrefixShieldedCommit)+4)
	copy(key, keyPrefixShieldedCommit)
	binary.BigEndian.PutUint32(key[len(keyPrefixShieldedCommit):], idx)
	return key
}

func nullifierKey(nf [32]byte) []byte {
	key := make([]byte, len(keyPrefixNullifier)+32)
	copy(key, keyPrefixNullifier)
	copy(key[len(keyPrefixNullifier):], nf[:])
	return key
}

// encodeAccount serialises an Account into a compact 80-byte fixed-size record.
func encodeAccount(acc *state.Account) []byte {
	buf := make([]byte, 80)
	binary.BigEndian.PutUint64(buf[0:], acc.Nonce)
	binary.BigEndian.PutUint64(buf[8:], acc.Balance)
	copy(buf[16:], acc.CodeHash[:])
	copy(buf[48:], acc.StorageRoot[:])
	return buf
}

// decodeAccount deserialises a flat account record.
func decodeAccount(data []byte) (*state.Account, error) {
	if len(data) != 80 {
		return nil, fmt.Errorf("account record: expected 80 bytes, got %d", len(data))
	}
	var acc state.Account
	acc.Nonce = binary.BigEndian.Uint64(data[0:])
	acc.Balance = binary.BigEndian.Uint64(data[8:])
	copy(acc.CodeHash[:], data[16:48])
	copy(acc.StorageRoot[:], data[48:80])
	return &acc, nil
}

// StateStore persists and loads account state, SMT trie nodes, and shielded pool data atomically.
type StateStore struct{ db *DB }

// NewStateStore wraps db in a StateStore.
func NewStateStore(db *DB) *StateStore { return &StateStore{db: db} }

func checkedUint32Index(i int) (uint32, error) {
	if i < 0 || i > math.MaxUint32 {
		return 0, fmt.Errorf("index %d out of uint32 range", i)
	}
	return uint32(i), nil // #nosec G115 -- bounds checked above
}

// DB returns the underlying storage handle.
func (s *StateStore) DB() *DB { return s.db }

// SaveState atomically persists dirty accounts (both "a:" and "acct:"), dirty contract
// storage slots, SMT trie nodes + root, and shielded pool / nullifier / commitment state.
func (s *StateStore) SaveState(st *state.DB) error {
	backend := &levelDBBackend{db: s.db}

	root, err := mpt.LoadRoot(backend)
	if err != nil {
		return fmt.Errorf("state store: load existing root: %w", err)
	}
	var trie *mpt.Trie
	if root == crypto.ZeroHash {
		trie = mpt.New(backend)
	} else {
		trie = mpt.NewWithRoot(backend, root)
	}

	type dirtyEntry struct {
		addr [crypto.AddressSize]byte
		acc  *state.Account
	}
	var entries []dirtyEntry
	st.ForEach(func(addr [crypto.AddressSize]byte, acc *state.Account) {
		entries = append(entries, dirtyEntry{addr, acc})
	})

	type dirtySlot struct {
		addr [crypto.AddressSize]byte
		slot uint32
		val  uint64
	}
	var slots []dirtySlot
	slotsByAddr := make(map[[crypto.AddressSize]byte]map[uint32]uint64)
	st.ForEachDirtyStorage(func(addr [crypto.AddressSize]byte, slot uint32, val uint64) {
		slots = append(slots, dirtySlot{addr, slot, val})
		m, ok := slotsByAddr[addr]
		if !ok {
			m = make(map[uint32]uint64)
			slotsByAddr[addr] = m
		}
		m[slot] = val
	})

	// Fold contract storage root updates deterministically before encoding account hashes.
	entryMap := make(map[[crypto.AddressSize]byte]*state.Account, len(entries)+len(slotsByAddr))
	for _, e := range entries {
		entryMap[e.addr] = e.acc
	}
	for addr, addrSlots := range slotsByAddr {
		acc, ok := entryMap[addr]
		if !ok {
			acc = st.GetAccount(addr)
			entryMap[addr] = acc
			entries = append(entries, dirtyEntry{addr, acc})
		}
		baseRoot := acc.StorageRoot
		if b, ok := st.StorageBaseRoot(addr); ok {
			baseRoot = b
		}
		acc.StorageRoot = state.ComputeStorageRoot(baseRoot, addrSlots)
	}

	// Update SMT for all dirty accounts and storage slots.
	for _, e := range entries {
		h := mpt.EncodeAccountHash(e.acc.Nonce, e.acc.Balance, e.acc.CodeHash, e.acc.StorageRoot)
		if err := trie.Update(e.addr, h); err != nil {
			return fmt.Errorf("state store: trie update: %w", err)
		}
	}
	for _, sl := range slots {
		var slotBytes [4]byte
		binary.BigEndian.PutUint32(slotBytes[:], sl.slot)
		storageKey := crypto.HashMany(sl.addr[:], slotBytes[:])
		var valHash [32]byte
		binary.BigEndian.PutUint64(valHash[24:], sl.val)
		if err := trie.Update(storageKey, valHash); err != nil {
			return fmt.Errorf("state store: trie storage update: %w", err)
		}
	}
	var rawTrieErr error
	st.ForEachRawTrieLeaf(func(k, v [crypto.HashSize]byte) {
		if rawTrieErr == nil {
			if err := trie.Update(k, v); err != nil {
				rawTrieErr = fmt.Errorf("state store: raw trie update: %w", err)
			}
		}
	})
	if rawTrieErr != nil {
		return rawTrieErr
	}

	// Atomically write trie nodes + root + flat account data + bytecode + shielded state + schema version with Sync=true.
	batch := s.db.NewBatch()
	stagedTrie := trie.StageCommit(&levelDBBatch{db: s.db.db, bat: batch})
	if !stagedTrie && root == crypto.ZeroHash {
		batch.Put([]byte("t:root"), root[:])
	}
	for _, e := range entries {
		encoded := encodeAccount(e.acc)
		batch.Put(accountKey(e.addr), encoded)
		h := mpt.EncodeAccountHash(e.acc.Nonce, e.acc.Balance, e.acc.CodeHash, e.acc.StorageRoot)
		batch.Put(accountHashKey(h), encoded)
	}
	st.ForEachDirtyCode(func(codeHash [crypto.HashSize]byte, code []byte) {
		k := make([]byte, len(keyPrefixCode)+crypto.HashSize)
		copy(k, keyPrefixCode)
		copy(k[len(keyPrefixCode):], codeHash[:])
		batch.Put(k, code)
	})

	// Persist shielded pool state, newly added nullifiers, and new commitment leaves.
	poolBal, nullifiers, commitments := st.ExportShieldedState()
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], poolBal)
	batch.Put(keyShieldedPool, b8[:])

	for _, nf := range nullifiers {
		nk := nullifierKey(nf)
		if raw, err := s.db.Get(nk); err != nil || len(raw) == 0 {
			batch.Put(nk, []byte{1})
		}
	}

	var prevCommitCount uint32
	if rawCnt, err := s.db.Get(keyShieldedCommitCount); err == nil && len(rawCnt) == 4 {
		prevCommitCount = binary.BigEndian.Uint32(rawCnt)
	}
	if len(commitments) > math.MaxUint32 {
		return errors.New("state store: commitment tree size overflow")
	}
	newCommitCount := uint32(len(commitments)) // #nosec G115 -- checked <= MaxUint32
	if newCommitCount < prevCommitCount {
		for idx := newCommitCount; idx < prevCommitCount; idx++ {
			batch.Delete(shieldedCommitKey(idx))
		}
		prevCommitCount = 0
	}
	for idx := prevCommitCount; idx < newCommitCount; idx++ {
		batch.Put(shieldedCommitKey(idx), commitments[idx][:])
	}
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], newCommitCount)
	batch.Put(keyShieldedCommitCount, b4[:])

	binary.BigEndian.PutUint32(b4[:], CurrentStorageSchemaVersion)
	batch.Put(keySchemaVersion, b4[:])

	if err := s.db.WriteSync(batch); err != nil {
		return fmt.Errorf("state store: synced batch write: %w", err)
	}

	trie.MarkClean()
	if st.HasPersistentBackend() {
		st.MarkCommitted(trie.Root())
	}
	return nil
}

// LoadState hydrates accounts, SMT trie, and shielded pool state from disk.
func (s *StateStore) LoadState() (*state.DB, error) {
	backend := &levelDBBackend{db: s.db}

	root, err := mpt.LoadRoot(backend)
	if err != nil {
		return nil, fmt.Errorf("state store load root: %w", err)
	}
	var trie *mpt.Trie
	if root == crypto.ZeroHash {
		trie = mpt.New(backend)
	} else {
		trie = mpt.NewWithRoot(backend, root)
	}

	st := state.NewStateDBWithTrie(trie)

	// Hydrate accounts from the flat account store ("a:").
	err = s.db.IterPrefix(keyPrefixAccount, func(key, val []byte) error {
		if len(key) != len(keyPrefixAccount)+crypto.AddressSize {
			return fmt.Errorf("invalid account key length %d", len(key))
		}
		var addr [crypto.AddressSize]byte
		copy(addr[:], key[len(keyPrefixAccount):])

		acc, err := decodeAccount(val)
		if err != nil {
			return fmt.Errorf("decode account %x: %w", addr[:4], err)
		}
		st.SetAccount(addr, acc)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("state store load accounts: %w", err)
	}

	// Hydrate shielded pool, nullifiers, and commitment leaves.
	var poolBal uint64
	if rawPool, err := s.db.Get(keyShieldedPool); err != nil {
		return nil, fmt.Errorf("state store load shielded pool: %w", err)
	} else if len(rawPool) > 0 {
		if len(rawPool) != 8 {
			return nil, fmt.Errorf("corrupt shielded pool record length %d", len(rawPool))
		}
		poolBal = binary.BigEndian.Uint64(rawPool)
	}

	var nullifiers [][32]byte
	if err := s.db.IterPrefix(keyPrefixNullifier, func(key, _ []byte) error {
		if len(key) != len(keyPrefixNullifier)+32 {
			return fmt.Errorf("corrupt nullifier key length %d", len(key))
		}
		var nf [32]byte
		copy(nf[:], key[len(keyPrefixNullifier):])
		nullifiers = append(nullifiers, nf)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("state store load nullifiers: %w", err)
	}

	type commitItem struct {
		idx uint32
		cm  [32]byte
	}
	var commitItems []commitItem
	if err := s.db.IterPrefix(keyPrefixShieldedCommit, func(key, val []byte) error {
		if len(key) != len(keyPrefixShieldedCommit)+4 || len(val) != 32 {
			return errors.New("corrupt shielded commitment record")
		}
		var cm [32]byte
		copy(cm[:], val)
		commitItems = append(commitItems, commitItem{
			idx: binary.BigEndian.Uint32(key[len(keyPrefixShieldedCommit):]),
			cm:  cm,
		})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("state store load commitments: %w", err)
	}
	sort.Slice(commitItems, func(i, j int) bool { return commitItems[i].idx < commitItems[j].idx })
	commitments := make([][32]byte, len(commitItems))
	for i, item := range commitItems {
		idx, err := checkedUint32Index(i)
		if err != nil {
			return nil, fmt.Errorf("state store commitment index overflow: %w", err)
		}
		if idx != item.idx {
			return nil, fmt.Errorf("corrupt shielded commitment index gap: want %d, got %d", i, item.idx)
		}
		commitments[i] = item.cm
	}

	if err := st.LoadShieldedState(poolBal, nullifiers, commitments); err != nil {
		return nil, fmt.Errorf("state store hydrate shielded state: %w", err)
	}

	return st, nil
}

// Used by tests and benchmarks.
var _ = bytes.Compare
