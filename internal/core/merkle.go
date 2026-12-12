package core

import (
	"github.com/oenexa/oenexa/internal/crypto"
)

// MerkleTree holds a simple binary Merkle tree built over SHA-3-256 leaf hashes.
type MerkleTree struct {
	Root   [crypto.HashSize]byte
	leaves [][crypto.HashSize]byte
}

// NewMerkleTree constructs a Merkle tree from a slice of leaf hashes.
func NewMerkleTree(leaves [][crypto.HashSize]byte) *MerkleTree {
	root := computeRoot(leaves)
	return &MerkleTree{Root: root, leaves: leaves}
}

// ComputeStrictMerkleRoot computes a CVE-2012-2459-resistant, domain-separated
// binary Merkle root (0x00 || leaf, 0x01 || left || right) without odd-leaf duplication.
func ComputeStrictMerkleRoot(txHashes [][crypto.HashSize]byte) [crypto.HashSize]byte {
	if len(txHashes) == 0 {
		return EmptyMerkleRoot()
	}
	current := make([][crypto.HashSize]byte, len(txHashes))
	for i, h := range txHashes {
		var leafBuf [1 + crypto.HashSize]byte
		leafBuf[0] = 0x00
		copy(leafBuf[1:], h[:])
		current[i] = crypto.Hash256(leafBuf[:])
	}
	for len(current) > 1 {
		nextLen := (len(current) + 1) / 2
		next := make([][crypto.HashSize]byte, 0, nextLen)
		for i := 0; i < len(current); i += 2 {
			if i+1 < len(current) {
				var nodeBuf [1 + 2*crypto.HashSize]byte
				nodeBuf[0] = 0x01
				copy(nodeBuf[1:], current[i][:])
				copy(nodeBuf[1+crypto.HashSize:], current[i+1][:])
				next = append(next, crypto.Hash256(nodeBuf[:]))
			} else {
				// Promote single odd child unchanged (never duplicate it to prevent malleability).
				next = append(next, current[i])
			}
		}
		current = next
	}
	return current[0]
}

// ComputeMerkleRoot builds a root hash from a slice of transaction hashes.
func ComputeMerkleRoot(txHashes [][crypto.HashSize]byte) [crypto.HashSize]byte {
	return computeRoot(txHashes)
}

// EmptyMerkleRoot returns the hash used when there are no transactions.
func EmptyMerkleRoot() [crypto.HashSize]byte {
	return crypto.Hash256([]byte("empty"))
}

func computeRoot(nodes [][crypto.HashSize]byte) [crypto.HashSize]byte {
	if len(nodes) == 0 {
		return EmptyMerkleRoot()
	}
	current := make([][crypto.HashSize]byte, len(nodes))
	copy(current, nodes)
	for len(current) > 1 {
		if len(current)%2 != 0 {
			// Duplicate last node for odd count.
			current = append(current, current[len(current)-1])
		}
		next := make([][crypto.HashSize]byte, len(current)/2)
		for i := 0; i < len(current); i += 2 {
			next[i/2] = crypto.HashMany(current[i][:], current[i+1][:])
		}
		current = next
	}
	return current[0]
}
