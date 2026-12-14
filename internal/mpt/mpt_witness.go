package mpt

import (
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/crypto"
)

const maxWitnessNodes = 100_000

// CollectWitnessNodes collects all minimal Sparse Merkle Trie nodes (branch and leaf
// encodings) required to verify and replay updates across the given addresses starting
// from this trie's current root.
func (t *Trie) CollectWitnessNodes(addrs ...[crypto.AddressSize]byte) ([][]byte, error) {
	if t == nil {
		return nil, errors.New("mpt: nil trie")
	}
	t.mu.RLock()
	defer t.mu.RUnlock()

	seen := make(map[[crypto.HashSize]byte]bool)
	var nodes [][]byte
	for _, addr := range addrs {
		if err := t.collectWitnessPathLocked(t.root, addr, 0, seen, &nodes); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

func (t *Trie) collectWitnessPathLocked(
	cur [crypto.HashSize]byte,
	addr [crypto.AddressSize]byte,
	depth int,
	seen map[[crypto.HashSize]byte]bool,
	out *[][]byte,
) error {
	if cur == zeroHash || depth > trieDepth {
		return nil
	}
	enc, err := t.loadNode(cur)
	if err != nil {
		return err
	}
	if len(enc) == 0 {
		return missingNodeErr(cur)
	}
	if !seen[cur] {
		seen[cur] = true
		cp := make([]byte, len(enc))
		copy(cp, enc)
		*out = append(*out, cp)
	}

	switch enc[0] {
	case nodeTypeLeaf:
		if len(enc) != leafNodeLen {
			return errors.New("mpt: corrupt leaf node length")
		}
		return nil
	case nodeTypeBranch:
		if len(enc) != branchNodeLen {
			return errors.New("mpt: corrupt branch node length")
		}
		var leftHash, rightHash [crypto.HashSize]byte
		copy(leftHash[:], enc[1:33])
		copy(rightHash[:], enc[33:65])
		if bit(addr, depth) == 0 {
			return t.collectWitnessPathLocked(leftHash, addr, depth+1, seen, out)
		}
		return t.collectWitnessPathLocked(rightHash, addr, depth+1, seen, out)
	default:
		return errors.New("mpt: unknown node type in witness path")
	}
}

// NewWitnessTrie builds a cryptographically content-addressed partial Trie anchored
// at root from the provided serialized branch/leaf witness nodes.
func NewWitnessTrie(root [crypto.HashSize]byte, nodes [][]byte) (*Trie, error) {
	if len(nodes) > maxWitnessNodes {
		return nil, fmt.Errorf("mpt: witness node count %d exceeds limit %d", len(nodes), maxWitnessNodes)
	}
	mb := newMapBackend()
	for i, raw := range nodes {
		if len(raw) == 0 {
			return nil, fmt.Errorf("mpt: empty witness node at index %d", i)
		}
		switch raw[0] {
		case nodeTypeLeaf:
			if len(raw) != leafNodeLen {
				return nil, fmt.Errorf("mpt: invalid witness leaf length %d at index %d", len(raw), i)
			}
		case nodeTypeBranch:
			if len(raw) != branchNodeLen {
				return nil, fmt.Errorf("mpt: invalid witness branch length %d at index %d", len(raw), i)
			}
		default:
			return nil, fmt.Errorf("mpt: unknown witness node type 0x%02x at index %d", raw[0], i)
		}
		h := crypto.Hash256(raw)
		if err := mb.Put(nodeKey(h), raw); err != nil {
			return nil, err
		}
	}
	return NewWithRoot(mb, root), nil
}
