package mpt

import (
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	leafNodeLen   = 1 + crypto.AddressSize + crypto.HashSize
	branchNodeLen = 1 + crypto.HashSize + crypto.HashSize
)

func missingNodeErr(h [crypto.HashSize]byte) error {
	return fmt.Errorf("mpt: missing node %x", h[:4])
}

// bit returns the depth-th bit of addr (MSB of byte 0 = bit 0).
func bit(addr [crypto.AddressSize]byte, depth int) int {
	byteIdx := depth / 8
	bitIdx := 7 - (depth % 8)
	return int((addr[byteIdx] >> bitIdx) & 1)
}

// insert recursively descends the trie and returns the new subtree root hash.
func (t *Trie) insert(cur [32]byte, addr [crypto.AddressSize]byte, val [32]byte, depth int) ([32]byte, error) {
	if depth == trieDepth {
		// We are at the leaf position. Write a new leaf node.
		return t.putLeaf(addr, val)
	}

	if cur == zeroHash {
		// Empty subtree — create a new leaf directly at this position.
		return t.putLeaf(addr, val)
	}

	enc, err := t.loadNode(cur)
	if err != nil {
		return zeroHash, err
	}
	if len(enc) == 0 {
		return zeroHash, missingNodeErr(cur)
	}

	switch enc[0] {
	case nodeTypeLeaf:
		if len(enc) != leafNodeLen {
			return zeroHash, errors.New("mpt: corrupt leaf node length")
		}
		// There is an existing leaf here. Check if it's the same address.
		var existingAddr [crypto.AddressSize]byte
		copy(existingAddr[:], enc[1:1+crypto.AddressSize])

		if existingAddr == addr {
			// Same address: overwrite with new value.
			return t.putLeaf(addr, val)
		}

		// Different address: we must split. Push the existing leaf down one
		// level and insert both.
		var existingVal [32]byte
		copy(existingVal[:], enc[1+crypto.AddressSize:leafNodeLen])

		var leftChild, rightChild [32]byte
		leftChild = zeroHash
		rightChild = zeroHash

		existingBit := bit(existingAddr, depth)
		newBit := bit(addr, depth)

		var err error
		if existingBit == 0 {
			leftChild, err = t.insert(zeroHash, existingAddr, existingVal, depth+1)
		} else {
			rightChild, err = t.insert(zeroHash, existingAddr, existingVal, depth+1)
		}
		if err != nil {
			return zeroHash, err
		}
		if newBit == 0 {
			leftChild, err = t.insert(leftChild, addr, val, depth+1)
		} else {
			rightChild, err = t.insert(rightChild, addr, val, depth+1)
		}
		if err != nil {
			return zeroHash, err
		}
		return t.putBranch(leftChild, rightChild)

	case nodeTypeBranch:
		if len(enc) != branchNodeLen {
			return zeroHash, errors.New("mpt: corrupt branch node length")
		}
		var leftHash, rightHash [32]byte
		copy(leftHash[:], enc[1:33])
		copy(rightHash[:], enc[33:65])

		b := bit(addr, depth)
		if b == 0 {
			newLeft, err := t.insert(leftHash, addr, val, depth+1)
			if err != nil {
				return zeroHash, err
			}
			return t.putBranch(newLeft, rightHash)
		}
		newRight, err := t.insert(rightHash, addr, val, depth+1)
		if err != nil {
			return zeroHash, err
		}
		return t.putBranch(leftHash, newRight)

	default:
		return zeroHash, errors.New("mpt: unknown node type")
	}
}

// remove recursively deletes an address and returns the new subtree root hash.
func (t *Trie) remove(cur [32]byte, addr [crypto.AddressSize]byte, depth int) ([32]byte, error) {
	if cur == zeroHash {
		return zeroHash, nil // not found — no-op
	}

	enc, err := t.loadNode(cur)
	if err != nil {
		return zeroHash, err
	}
	if len(enc) == 0 {
		return zeroHash, missingNodeErr(cur)
	}

	switch enc[0] {
	case nodeTypeLeaf:
		if len(enc) != leafNodeLen {
			return zeroHash, errors.New("mpt: corrupt leaf node length")
		}
		var existingAddr [crypto.AddressSize]byte
		copy(existingAddr[:], enc[1:1+crypto.AddressSize])
		if existingAddr == addr {
			return zeroHash, nil // remove this leaf
		}
		return cur, nil // different address — no change

	case nodeTypeBranch:
		if len(enc) != branchNodeLen {
			return zeroHash, errors.New("mpt: corrupt branch node length")
		}
		var leftHash, rightHash [32]byte
		copy(leftHash[:], enc[1:33])
		copy(rightHash[:], enc[33:65])

		b := bit(addr, depth)
		if b == 0 {
			newLeft, err := t.remove(leftHash, addr, depth+1)
			if err != nil {
				return zeroHash, err
			}
			return t.collapseBranch(newLeft, rightHash)
		}
		newRight, err := t.remove(rightHash, addr, depth+1)
		if err != nil {
			return zeroHash, err
		}
		return t.collapseBranch(leftHash, newRight)

	default:
		return zeroHash, errors.New("mpt: unknown node type during remove")
	}
}

func (t *Trie) collapseBranch(left, right [32]byte) ([32]byte, error) {
	if left == zeroHash && right == zeroHash {
		return zeroHash, nil
	}
	if left == zeroHash {
		renc, err := t.loadNode(right)
		if err != nil {
			return zeroHash, err
		}
		if len(renc) == 0 {
			return zeroHash, missingNodeErr(right)
		}
		if len(renc) == leafNodeLen && renc[0] == nodeTypeLeaf {
			return right, nil
		}
	} else if right == zeroHash {
		lenc, err := t.loadNode(left)
		if err != nil {
			return zeroHash, err
		}
		if len(lenc) == 0 {
			return zeroHash, missingNodeErr(left)
		}
		if len(lenc) == leafNodeLen && lenc[0] == nodeTypeLeaf {
			return left, nil
		}
	}
	return t.putBranch(left, right)
}

// getLeafValue searches for the value hash stored at addr.
func (t *Trie) getLeafValue(cur [32]byte, addr [crypto.AddressSize]byte, depth int) ([32]byte, error) {
	if cur == zeroHash {
		return zeroHash, nil
	}
	enc, err := t.loadNode(cur)
	if err != nil {
		return zeroHash, err
	}
	if len(enc) == 0 {
		return zeroHash, missingNodeErr(cur)
	}

	switch enc[0] {
	case nodeTypeLeaf:
		if len(enc) != leafNodeLen {
			return zeroHash, errors.New("mpt: corrupt leaf node length")
		}
		var existingAddr [crypto.AddressSize]byte
		copy(existingAddr[:], enc[1:1+crypto.AddressSize])
		if existingAddr != addr {
			return zeroHash, nil
		}
		var val [32]byte
		copy(val[:], enc[1+crypto.AddressSize:leafNodeLen])
		return val, nil

	case nodeTypeBranch:
		if len(enc) != branchNodeLen {
			return zeroHash, errors.New("mpt: corrupt branch node length")
		}
		var leftHash, rightHash [32]byte
		copy(leftHash[:], enc[1:33])
		copy(rightHash[:], enc[33:65])

		if bit(addr, depth) == 0 {
			return t.getLeafValue(leftHash, addr, depth+1)
		}
		return t.getLeafValue(rightHash, addr, depth+1)

	default:
		return zeroHash, errors.New("mpt: unknown node type during get")
	}
}

// collectProof records the sibling hash at each level of an inclusion path.
func (t *Trie) collectProof(cur [32]byte, addr [crypto.AddressSize]byte, depth int, proof [][32]byte) ([][32]byte, error) {
	if depth == trieDepth {
		return proof, nil
	}
	if cur == zeroHash {
		return nil, errors.New("mpt: address not in trie")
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
		if existingAddr != addr {
			return nil, errors.New("mpt: address not in trie")
		}
		proof = append(proof, cur)
		for i := depth + 1; i < trieDepth; i++ {
			proof = append(proof, zeroHash)
		}
		return proof, nil
	}
	if enc[0] != nodeTypeBranch || len(enc) != branchNodeLen {
		return nil, errors.New("mpt: corrupt branch node in proof")
	}

	var leftHash, rightHash [32]byte
	copy(leftHash[:], enc[1:33])
	copy(rightHash[:], enc[33:65])

	if bit(addr, depth) == 0 {
		proof = append(proof, rightHash)
		return t.collectProof(leftHash, addr, depth+1, proof)
	}
	proof = append(proof, leftHash)
	return t.collectProof(rightHash, addr, depth+1, proof)
}

// putLeaf encodes and caches a leaf node, returning its content hash.
func (t *Trie) putLeaf(addr [crypto.AddressSize]byte, val [32]byte) ([32]byte, error) {
	enc := make([]byte, 1+crypto.AddressSize+crypto.HashSize)
	enc[0] = nodeTypeLeaf
	copy(enc[1:], addr[:])
	copy(enc[1+crypto.AddressSize:], val[:])
	return t.cacheNode(enc), nil
}

// putBranch encodes and caches a branch node, returning its content hash.
// If both children are zero, the branch itself is considered empty.
func (t *Trie) putBranch(left, right [32]byte) ([32]byte, error) {
	if left == zeroHash && right == zeroHash {
		return zeroHash, nil
	}
	enc := make([]byte, 1+32+32)
	enc[0] = nodeTypeBranch
	copy(enc[1:], left[:])
	copy(enc[33:], right[:])
	return t.cacheNode(enc), nil
}

// cacheNode stores enc in the dirty cache under its content hash and returns
// that hash.
func (t *Trie) cacheNode(enc []byte) [32]byte {
	h := crypto.Hash256(enc)
	t.nodeCache[h] = enc
	return h
}

// loadNode retrieves a node encoding by its hash. It checks the dirty cache
// first (avoiding disk reads for nodes written in the current block), then
// falls back to the persistent backend.
func (t *Trie) loadNode(h [32]byte) ([]byte, error) {
	if h == zeroHash {
		return nil, nil
	}
	// Check dirty cache first (no disk I/O).
	if enc, ok := t.nodeCache[h]; ok {
		return enc, nil
	}
	// Load from persistent backend.
	key := nodeKey(h)
	enc, err := t.backend.Get(key)
	if err != nil {
		return nil, fmt.Errorf("mpt load node %x: %w", h[:4], err)
	}
	return enc, nil
}

// nodeKey builds the LevelDB key for a trie node: "t:" + hash[32].
func nodeKey(h [32]byte) []byte {
	key := make([]byte, len(dbKeyPrefix)+crypto.HashSize)
	copy(key, dbKeyPrefix)
	copy(key[len(dbKeyPrefix):], h[:])
	return key
}
