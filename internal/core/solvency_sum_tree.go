package core

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/big"

	"github.com/oenexa/oenexa/internal/crypto"
)

var (
	// ErrNegativeBalanceProhibited is returned when any client liability is negative.
	ErrNegativeBalanceProhibited = errors.New("solvency: negative client balance is strictly prohibited")
	// ErrLeafNotFound is returned when an account proof is requested for a nonexistent leaf.
	ErrLeafNotFound = errors.New("solvency: client leaf not found in tree")
	// ErrInvalidProof is returned when a Merkle sum proof fails cryptographic validation.
	ErrInvalidProof = errors.New("solvency: invalid proof path or sum mismatch")
)

// ClientLiabilityLeaf represents a verifiable client deposit record.
type ClientLiabilityLeaf struct {
	AccountID string
	Balance   *big.Int
}

// SumTreeNode holds both the cryptographic hash and aggregated subtree liability sum.
type SumTreeNode struct {
	Hash [crypto.HashSize]byte
	Sum  *big.Int
}

// SolvencySumProof allows an individual client to cryptographically prove that
// their positive balance is included in the published exchange liability root.
type SolvencySumProof struct {
	AccountID string
	Balance   *big.Int
	Siblings  []SumTreeNode
	IsLeft    []bool // true if the sibling is to the left of the current node
}

// SolvencySumTree is a specialized binary Merkle tree with aggregate sums for Proof of Solvency.
type SolvencySumTree struct {
	Root   *SumTreeNode
	leaves []ClientLiabilityLeaf
	layers [][]*SumTreeNode
}

func writeLenPrefixed(buf *bytes.Buffer, b []byte) {
	var b4 [4]byte
	n := len(b)
	if n > math.MaxUint32 {
		n = math.MaxUint32
	}
	binary.BigEndian.PutUint32(b4[:], uint32(n)) // #nosec G115 -- clamped to MaxUint32
	buf.Write(b4[:])
	buf.Write(b[:n])
}

// HashLiabilityLeaf computes the domain-separated, length-delimited cryptographic digest of a client balance leaf.
func HashLiabilityLeaf(accountID string, balance *big.Int) [crypto.HashSize]byte {
	var buf bytes.Buffer
	buf.WriteString("OENEXA_SOLVENCY_LEAF_V2:")
	writeLenPrefixed(&buf, []byte(accountID))
	if balance != nil {
		writeLenPrefixed(&buf, balance.Bytes())
	} else {
		writeLenPrefixed(&buf, nil)
	}
	return crypto.Hash256(buf.Bytes())
}

// HashSumNodes computes the domain-separated, length-delimited parent node digest.
func HashSumNodes(leftHash [crypto.HashSize]byte, leftSum *big.Int, rightHash [crypto.HashSize]byte, rightSum *big.Int) [crypto.HashSize]byte {
	var buf bytes.Buffer
	buf.WriteString("OENEXA_SOLVENCY_NODE_V2:")
	buf.Write(leftHash[:])
	if leftSum != nil {
		writeLenPrefixed(&buf, leftSum.Bytes())
	} else {
		writeLenPrefixed(&buf, nil)
	}
	buf.Write(rightHash[:])
	if rightSum != nil {
		writeLenPrefixed(&buf, rightSum.Bytes())
	} else {
		writeLenPrefixed(&buf, nil)
	}
	return crypto.Hash256(buf.Bytes())
}

var emptySolvencyPadHash = crypto.Hash256([]byte("OENEXA_SOLVENCY_EMPTY_PAD_V2"))

// NewSolvencySumTree constructs a Merkle Sum Tree over the provided client liability leaves.
// Odd layers pair a solitary node with a zero-sum canonical padding sibling so aggregate
// liabilities remain exact without duplicating balances.
func NewSolvencySumTree(leaves []ClientLiabilityLeaf) (*SolvencySumTree, error) {
	if len(leaves) == 0 {
		return &SolvencySumTree{
			Root: &SumTreeNode{
				Hash: EmptyMerkleRoot(),
				Sum:  big.NewInt(0),
			},
			leaves: nil,
			layers: nil,
		}, nil
	}

	leafNodes := make([]*SumTreeNode, len(leaves))
	for i, leaf := range leaves {
		if leaf.Balance == nil || leaf.Balance.Sign() < 0 {
			return nil, fmt.Errorf("%w for account %s", ErrNegativeBalanceProhibited, leaf.AccountID)
		}
		leafNodes[i] = &SumTreeNode{
			Hash: HashLiabilityLeaf(leaf.AccountID, leaf.Balance),
			Sum:  new(big.Int).Set(leaf.Balance),
		}
	}

	layers := [][]*SumTreeNode{leafNodes}
	current := leafNodes

	for len(current) > 1 {
		var next []*SumTreeNode
		for i := 0; i < len(current); i += 2 {
			left := current[i]
			if i+1 < len(current) {
				right := current[i+1]
				parentSum := new(big.Int).Add(left.Sum, right.Sum)
				parentHash := HashSumNodes(left.Hash, left.Sum, right.Hash, right.Sum)
				next = append(next, &SumTreeNode{Hash: parentHash, Sum: parentSum})
			} else {
				zeroSum := big.NewInt(0)
				parentSum := new(big.Int).Set(left.Sum)
				parentHash := HashSumNodes(left.Hash, left.Sum, emptySolvencyPadHash, zeroSum)
				next = append(next, &SumTreeNode{Hash: parentHash, Sum: parentSum})
			}
		}
		layers = append(layers, next)
		current = next
	}

	return &SolvencySumTree{
		Root:   current[0],
		leaves: leaves,
		layers: layers,
	}, nil
}

// GenerateProof creates a Merkle inclusion proof for a specified account ID.
func (tree *SolvencySumTree) GenerateProof(accountID string) (*SolvencySumProof, error) {
	if tree == nil {
		return nil, fmt.Errorf("%w: nil tree", ErrLeafNotFound)
	}
	idx := -1
	for i, leaf := range tree.leaves {
		if leaf.AccountID == accountID {
			idx = i
			break
		}
	}
	if idx == -1 {
		return nil, fmt.Errorf("%w: %s", ErrLeafNotFound, accountID)
	}

	proof := &SolvencySumProof{
		AccountID: tree.leaves[idx].AccountID,
		Balance:   new(big.Int).Set(tree.leaves[idx].Balance),
		Siblings:  make([]SumTreeNode, 0, len(tree.layers)-1),
		IsLeft:    make([]bool, 0, len(tree.layers)-1),
	}

	currIdx := idx
	for layerIdx := 0; layerIdx < len(tree.layers)-1; layerIdx++ {
		layer := tree.layers[layerIdx]
		var siblingNode *SumTreeNode
		var isLeft bool

		if currIdx%2 == 0 {
			if currIdx+1 < len(layer) {
				siblingNode = layer[currIdx+1]
			} else {
				siblingNode = &SumTreeNode{Hash: emptySolvencyPadHash, Sum: big.NewInt(0)}
			}
			isLeft = false
		} else {
			siblingNode = layer[currIdx-1]
			isLeft = true
		}

		proof.Siblings = append(proof.Siblings, SumTreeNode{
			Hash: siblingNode.Hash,
			Sum:  new(big.Int).Set(siblingNode.Sum),
		})
		proof.IsLeft = append(proof.IsLeft, isLeft)
		currIdx = currIdx / 2
	}

	return proof, nil
}

// VerifySolvencyProof checks if a given inclusion proof matches the published root hash and sum.
func VerifySolvencyProof(root *SumTreeNode, proof *SolvencySumProof) (bool, error) {
	if root == nil || root.Sum == nil || proof == nil {
		return false, ErrInvalidProof
	}
	if root.Sum.Sign() < 0 {
		return false, ErrNegativeBalanceProhibited
	}
	if proof.Balance == nil || proof.Balance.Sign() < 0 {
		return false, ErrNegativeBalanceProhibited
	}
	if len(proof.Siblings) != len(proof.IsLeft) {
		return false, fmt.Errorf("%w: siblings/direction length mismatch", ErrInvalidProof)
	}

	currHash := HashLiabilityLeaf(proof.AccountID, proof.Balance)
	currSum := new(big.Int).Set(proof.Balance)

	for i := 0; i < len(proof.Siblings); i++ {
		sibling := proof.Siblings[i]
		if sibling.Sum == nil || sibling.Sum.Sign() < 0 {
			return false, ErrNegativeBalanceProhibited
		}

		prevSum := new(big.Int).Set(currSum)
		if proof.IsLeft[i] {
			currSum = new(big.Int).Add(sibling.Sum, prevSum)
			currHash = HashSumNodes(sibling.Hash, sibling.Sum, currHash, prevSum)
		} else {
			currSum = new(big.Int).Add(prevSum, sibling.Sum)
			currHash = HashSumNodes(currHash, prevSum, sibling.Hash, sibling.Sum)
		}
	}

	if currHash != root.Hash {
		return false, fmt.Errorf("%w: root hash mismatch", ErrInvalidProof)
	}
	if currSum.Cmp(root.Sum) != 0 {
		return false, fmt.Errorf("%w: root sum mismatch", ErrInvalidProof)
	}
	return true, nil
}
