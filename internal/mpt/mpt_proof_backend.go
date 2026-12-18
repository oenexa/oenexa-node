package mpt

import (
	"errors"
	"strings"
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

// IterPrefix calls fn for every entry whose key starts with prefix.
func (m *mapBackend) IterPrefix(prefix []byte, fn func(key, val []byte) error) error {
	p := string(prefix)
	type kv struct{ k, v []byte }
	m.mu.RLock()
	items := make([]kv, 0, len(m.data))
	for k, v := range m.data {
		if !strings.HasPrefix(k, p) {
			continue
		}
		kk := []byte(k)
		vv := make([]byte, len(v))
		copy(vv, v)
		items = append(items, kv{kk, vv})
	}
	m.mu.RUnlock()
	for _, it := range items {
		if err := fn(it.k, it.v); err != nil {
			return err
		}
	}
	return nil
}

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
			// Non-zero sibling at level i:
			//   (a) The shortcut sentinel (the compact leaf hash stored in proof[d] for d < trieDepth), OR
			//   (b) A real branch sibling ONLY at full depth (i == trieDepth - 1).
			if sibling == leafHash {
				cur = leafHash
				leafSet = true
				continue
			}
			if i != trieDepth-1 {
				return false
			}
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

	if !leafSet {
		return false
	}

	return cur == expectedRoot
}

// ExclusionProof proves that an address is absent from an SMT root, either
// via an empty subtree at Depth or a compact leaf for ConflictAddr sharing the prefix.
type ExclusionProof struct {
	Depth         int
	Siblings      [][32]byte
	EmptySubtree  bool
	ConflictAddr  [crypto.AddressSize]byte
	ConflictValue [32]byte
}

// ProveExclusion constructs a cryptographic non-membership proof for addr.
func (t *Trie) ProveExclusion(addr [crypto.AddressSize]byte) (*ExclusionProof, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	cur := t.root
	var siblings [][32]byte
	for depth := 0; depth < trieDepth; depth++ {
		if cur == zeroHash {
			return &ExclusionProof{
				Depth:        depth,
				Siblings:     siblings,
				EmptySubtree: true,
			}, nil
		}
		enc, err := t.loadNode(cur)
		if err != nil {
			return nil, err
		}
		if len(enc) == 0 {
			return nil, missingNodeErr(cur)
		}
		if enc[0] == nodeTypeLeaf {
			if len(enc) != leafNodeLen {
				return nil, errors.New("mpt: corrupt leaf node length")
			}
			var existingAddr [crypto.AddressSize]byte
			copy(existingAddr[:], enc[1:1+crypto.AddressSize])
			if existingAddr == addr {
				return nil, errors.New("mpt: address exists in trie")
			}
			var val [32]byte
			copy(val[:], enc[1+crypto.AddressSize:leafNodeLen])
			return &ExclusionProof{
				Depth:         depth,
				Siblings:      siblings,
				ConflictAddr:  existingAddr,
				ConflictValue: val,
			}, nil
		}
		if enc[0] != nodeTypeBranch || len(enc) != branchNodeLen {
			return nil, errors.New("mpt: corrupt branch node")
		}
		var leftHash, rightHash [32]byte
		copy(leftHash[:], enc[1:33])
		copy(rightHash[:], enc[33:65])
		if bit(addr, depth) == 0 {
			siblings = append(siblings, rightHash)
			cur = leftHash
		} else {
			siblings = append(siblings, leftHash)
			cur = rightHash
		}
	}
	if cur == zeroHash {
		return &ExclusionProof{
			Depth:        trieDepth,
			Siblings:     siblings,
			EmptySubtree: true,
		}, nil
	}
	return nil, errors.New("mpt: address exists in trie")
}

// VerifyExclusionProof validates an exclusion proof against expectedRoot.
func VerifyExclusionProof(expectedRoot [32]byte, addr [crypto.AddressSize]byte, p *ExclusionProof) bool {
	if p == nil || p.Depth < 0 || p.Depth > trieDepth || len(p.Siblings) != p.Depth {
		return false
	}
	var cur [32]byte
	if p.EmptySubtree {
		if p.Depth == 0 {
			return expectedRoot == zeroHash
		}
		cur = zeroHash
	} else {
		if p.Depth == trieDepth || p.ConflictAddr == addr {
			return false
		}
		for i := 0; i < p.Depth; i++ {
			if bit(p.ConflictAddr, i) != bit(addr, i) {
				return false
			}
		}
		var leafEnc [leafNodeLen]byte
		leafEnc[0] = nodeTypeLeaf
		copy(leafEnc[1:], p.ConflictAddr[:])
		copy(leafEnc[1+crypto.AddressSize:], p.ConflictValue[:])
		cur = crypto.Hash256(leafEnc[:])
	}
	for i := p.Depth - 1; i >= 0; i-- {
		sib := p.Siblings[i]
		if cur == zeroHash && sib == zeroHash {
			return false
		}
		var branchEnc [branchNodeLen]byte
		branchEnc[0] = nodeTypeBranch
		if bit(addr, i) == 0 {
			copy(branchEnc[1:], cur[:])
			copy(branchEnc[33:], sib[:])
		} else {
			copy(branchEnc[1:], sib[:])
			copy(branchEnc[33:], cur[:])
		}
		cur = crypto.Hash256(branchEnc[:])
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
