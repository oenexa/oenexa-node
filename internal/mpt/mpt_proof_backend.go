package mpt

import (
	"sync"

	"github.com/oenexa/oenexa/internal/crypto"
)

// mapBackend is a pure in-memory Backend backed by a Go map.
// It is not goroutine-safe; the Trie's mutex provides the needed protection.
type mapBackend struct {
	mu   sync.RWMutex
	data map[string][]byte
}

func newMapBackend() *mapBackend { return &mapBackend{data: make(map[string][]byte)} }

func (m *mapBackend) Put(key, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(value))
	copy(cp, value)
	m.data[string(key)] = cp
	return nil
}

func (m *mapBackend) Get(key []byte) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[string(key)]
	if !ok {
		return nil, nil
	}
	cp := make([]byte, len(v))
	copy(cp, v)
	return cp, nil
}

func (m *mapBackend) NewBatch() Batch { return &mapBatch{b: m} }

// mapBatch accumulates writes and applies them to the mapBackend on Write().
type mapBatch struct {
	b      *mapBackend
	writes []mapWrite
}

type mapWrite struct{ k, v []byte }

func (b *mapBatch) Put(key, value []byte) {
	kk := make([]byte, len(key))
	vv := make([]byte, len(value))
	copy(kk, key)
	copy(vv, value)
	b.writes = append(b.writes, mapWrite{kk, vv})
}

func (b *mapBatch) Write() error {
	b.b.mu.Lock()
	defer b.b.mu.Unlock()
	for _, w := range b.writes {
		b.b.data[string(w.k)] = w.v
	}
	return nil
}

// VerifyProof checks that addr with valueHash is included in the trie whose
// root is expectedRoot. Proof must be the trieDepth-element path returned
// by Trie.Prove.
//
// Proof format (from collectProof):
//   - For each branch level descended, proof[i] = sibling hash.
//   - When a compact leaf shortcut is hit at depth d: proof[d] = leaf node
//     hash (the full subtree), proof[d+1..] = zeroHash (unused).
//   - When an empty subtree is hit: proof[i..] = zeroHash.
//
// Returns true when the proof is valid.
func VerifyProof(
	expectedRoot [32]byte,
	addr [crypto.AddressSize]byte,
	valueHash [32]byte,
	proof [][32]byte,
) bool {
	if len(proof) != trieDepth {
		return false
	}

	// Compute the hash of the leaf node for addr/valueHash.
	leafEnc := make([]byte, 1+crypto.AddressSize+crypto.HashSize)
	leafEnc[0] = nodeTypeLeaf
	copy(leafEnc[1:], addr[:])
	copy(leafEnc[1+crypto.AddressSize:], valueHash[:])
	leafHash := crypto.Hash256(leafEnc)

	// Walk from the deepest level back to the root.
	// cur starts as zeroHash; we populate it once we identify the leaf level.
	cur := zeroHash
	leafSet := false

	for i := trieDepth - 1; i >= 0; i-- {
		sibling := proof[i]

		if !leafSet {
			// Scan from the bottom upward looking for the shortcut sentinel or
			// real branch levels. If both cur and sibling are zero, we are still
			// in unused padding territory — skip.
			if sibling == zeroHash {
				continue // still in the zero-padded region
			}
			// Non-zero sibling at level i: this could be:
			//   (a) A real branch sibling — meaning our leaf IS at this level
			//       because it was compacted, OR
			//   (b) The shortcut sentinel (the compact leaf hash stored in proof[d]).
			//
			// We detect case (b): if proof[i] == leafHash, the leaf was stored
			// at exactly depth i and the proof entry is the sentinel.
			if sibling == leafHash {
				// Sentinel: the leaf IS at depth i. Set cur = leafHash.
				cur = leafHash
				leafSet = true
				continue
			}
			// Case (a): real branch level. Our leaf is a compact leaf that was
			// stored at exactly depth i+1 (or deeper), so cur = leafHash now.
			cur = leafHash
			leafSet = true
			// Fall through to combine cur with sibling below.
		}

		// Combine cur with its sibling at level i.
		if cur == zeroHash && sibling == zeroHash {
			cur = zeroHash
			continue
		}
		var branchEnc [65]byte
		branchEnc[0] = nodeTypeBranch
		if bit(addr, i) == 0 {
			copy(branchEnc[1:], cur[:])
			copy(branchEnc[33:], sibling[:])
		} else {
			copy(branchEnc[1:], sibling[:])
			copy(branchEnc[33:], cur[:])
		}
		cur = crypto.Hash256(branchEnc[:])
	}

	// If the leaf was never set, the proof only had zeros (empty trie path).
	// In that case check if the trie is empty.
	if !leafSet {
		cur = leafHash
	}

	return cur == expectedRoot
}

// LevelDBBackend wraps a *storage.DB to satisfy the mpt.Backend interface.
// Import storage in the caller, not here, to avoid a circular dependency.
type LevelDBBackend struct {
	// Put, Get, and NewBatch are satisfied by embedding a function table so
	// that the mpt package stays free of a direct import of internal/storage.
	PutFn      func(key, value []byte) error
	GetFn      func(key []byte) ([]byte, error)
	NewBatchFn func() Batch
}

func (l *LevelDBBackend) Put(key, value []byte) error { return l.PutFn(key, value) }

func (l *LevelDBBackend) Get(key []byte) ([]byte, error) { return l.GetFn(key) }

func (l *LevelDBBackend) NewBatch() Batch { return l.NewBatchFn() }
