package zk

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"sync"

	"github.com/oenexa/oenexa/internal/crypto"
)

// RollupTreeDepth defines the depth (2^24 = 16,777,216 slots) of the ZK-friendly
// MiMC-BN254 L2 sparse state tree proved inside RollupTxStepCircuit.
const RollupTreeDepth = 24

var (
	emptySubtreeOnce  sync.Once
	emptySubtreeRoots [RollupTreeDepth + 1]*big.Int
)

func initEmptySubtreeRoots() {
	emptySubtreeOnce.Do(func() {
		emptySubtreeRoots[0] = big.NewInt(0)
		for d := 0; d < RollupTreeDepth; d++ {
			next, err := HashFields(TagL2Merkle, emptySubtreeRoots[d], emptySubtreeRoots[d])
			if err != nil {
				panic(fmt.Sprintf("zk: init empty subtree root d=%d: %v", d, err))
			}
			emptySubtreeRoots[d+1] = next
		}
	})
}

// EmptySubtreeRoot returns the canonical empty subtree digest at tree depth d.
func EmptySubtreeRoot(depth int) *big.Int {
	initEmptySubtreeRoots()
	return new(big.Int).Set(emptySubtreeRoots[depth])
}

// RollupAccount stores an L2 account state inside ZKStateTree.
type RollupAccount struct {
	Address     [crypto.AddressSize]byte
	Nonce       uint64
	Balance     uint64
	Initialized bool
}

// ComputeAccountSlot deterministically derives the 24-bit tree slot for addr
// using MiMC(TagL2AddrSlot, addrHi, addrLo), matching in-circuit bit extraction.
func ComputeAccountSlot(addr [crypto.AddressSize]byte) (uint32, error) {
	hi, lo := AddressTo128Limbs(addr)
	slotFr, err := HashFields(TagL2AddrSlot, hi, lo)
	if err != nil {
		return 0, err
	}
	raw, err := CanonicalBytesFromBigInt(slotFr)
	if err != nil {
		return 0, err
	}
	slot := (uint32(raw[29]) << 16) | (uint32(raw[30]) << 8) | uint32(raw[31])
	return slot, nil
}

// RollupLeafHash computes the MiMC-BN254 leaf digest for acct (0 if uninitialized).
func RollupLeafHash(acct RollupAccount) (*big.Int, error) {
	if !acct.Initialized {
		return big.NewInt(0), nil
	}
	hi, lo := AddressTo128Limbs(acct.Address)
	return HashFields(
		TagL2Leaf,
		hi, lo,
		new(big.Int).SetUint64(acct.Nonce),
		new(big.Int).SetUint64(acct.Balance),
	)
}

// ZKStateTree maintains an incremental Sparse Merkle Tree of depth RollupTreeDepth
// using MiMC-BN254 hashing aligned with RollupTxStepCircuit.
type ZKStateTree struct {
	mu       sync.RWMutex
	accounts map[uint32]RollupAccount
}

// NewZKStateTree constructs an empty depth-24 MiMC L2 state tree.
func NewZKStateTree() *ZKStateTree {
	initEmptySubtreeRoots()
	return &ZKStateTree{
		accounts: make(map[uint32]RollupAccount),
	}
}

// Clone creates an independent snapshot copy of the tree.
func (t *ZKStateTree) Clone() *ZKStateTree {
	t.mu.RLock()
	defer t.mu.RUnlock()
	cp := make(map[uint32]RollupAccount, len(t.accounts))
	for k, v := range t.accounts {
		cp[k] = v
	}
	return &ZKStateTree{accounts: cp}
}

func (t *ZKStateTree) replaceFrom(other *ZKStateTree) {
	other.mu.RLock()
	cp := make(map[uint32]RollupAccount, len(other.accounts))
	for k, v := range other.accounts {
		cp[k] = v
	}
	other.mu.RUnlock()

	t.mu.Lock()
	t.accounts = cp
	t.mu.Unlock()
}

// GetAccount retrieves the RollupAccount for addr (Initialized=false if absent).
func (t *ZKStateTree) GetAccount(addr [crypto.AddressSize]byte) (RollupAccount, uint32, error) {
	slot, err := ComputeAccountSlot(addr)
	if err != nil {
		return RollupAccount{}, 0, err
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	acct, ok := t.accounts[slot]
	if !ok {
		return RollupAccount{Address: addr}, slot, nil
	}
	if acct.Address != addr {
		return RollupAccount{}, 0, fmt.Errorf("zk tree: slot collision for address %x", addr[:4])
	}
	return acct, slot, nil
}

// SetAccount writes an initialized account record for addr.
func (t *ZKStateTree) SetAccount(addr [crypto.AddressSize]byte, nonce, balance uint64) error {
	if addr == ([crypto.AddressSize]byte{}) {
		return errors.New("zk tree: cannot set zero address")
	}
	slot, err := ComputeAccountSlot(addr)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing, ok := t.accounts[slot]; ok && existing.Address != addr {
		return fmt.Errorf("zk tree: slot %d occupied by another address", slot)
	}
	t.accounts[slot] = RollupAccount{
		Address:     addr,
		Nonce:       nonce,
		Balance:     balance,
		Initialized: true,
	}
	return nil
}

// Root computes the canonical 32-byte BN254 MiMC state root.
func (t *ZKStateTree) Root() ([32]byte, error) {
	rootFr, err := t.RootScalar()
	if err != nil {
		return [32]byte{}, err
	}
	return CanonicalBytesFromBigInt(rootFr)
}

// RootScalar computes the canonical field-element root of the sparse tree.
func (t *ZKStateTree) RootScalar() (*big.Int, error) {
	initEmptySubtreeRoots()
	t.mu.RLock()
	levelNodes := make(map[uint32]*big.Int, len(t.accounts))
	for slot, acct := range t.accounts {
		lh, err := RollupLeafHash(acct)
		if err != nil {
			t.mu.RUnlock()
			return nil, err
		}
		if lh.Sign() != 0 {
			levelNodes[slot] = lh
		}
	}
	t.mu.RUnlock()

	for d := 0; d < RollupTreeDepth; d++ {
		if len(levelNodes) == 0 {
			return new(big.Int).Set(emptySubtreeRoots[RollupTreeDepth]), nil
		}
		parentIdx := make(map[uint32]struct{}, len(levelNodes))
		for idx := range levelNodes {
			parentIdx[idx>>1] = struct{}{}
		}
		nextLevel := make(map[uint32]*big.Int, len(parentIdx))
		for p := range parentIdx {
			left := levelNodes[p<<1]
			if left == nil {
				left = emptySubtreeRoots[d]
			}
			right := levelNodes[(p<<1)|1]
			if right == nil {
				right = emptySubtreeRoots[d]
			}
			h, err := HashFields(TagL2Merkle, left, right)
			if err != nil {
				return nil, err
			}
			if h.Cmp(emptySubtreeRoots[d+1]) != 0 {
				nextLevel[p] = h
			}
		}
		levelNodes = nextLevel
	}
	if root := levelNodes[0]; root != nil {
		return root, nil
	}
	return new(big.Int).Set(emptySubtreeRoots[RollupTreeDepth]), nil
}

// WitnessSiblings computes the exact 24 sibling digests along the path for slot.
func (t *ZKStateTree) WitnessSiblings(slot uint32) ([RollupTreeDepth]*big.Int, error) {
	initEmptySubtreeRoots()
	var siblings [RollupTreeDepth]*big.Int

	t.mu.RLock()
	levelNodes := make(map[uint32]*big.Int, len(t.accounts))
	for s, acct := range t.accounts {
		lh, err := RollupLeafHash(acct)
		if err != nil {
			t.mu.RUnlock()
			return siblings, err
		}
		if lh.Sign() != 0 {
			levelNodes[s] = lh
		}
	}
	t.mu.RUnlock()

	curr := slot
	for d := 0; d < RollupTreeDepth; d++ {
		sibIdx := curr ^ 1
		if sib := levelNodes[sibIdx]; sib != nil {
			siblings[d] = new(big.Int).Set(sib)
		} else {
			siblings[d] = new(big.Int).Set(emptySubtreeRoots[d])
		}

		parentIdx := make(map[uint32]struct{}, len(levelNodes))
		for idx := range levelNodes {
			parentIdx[idx>>1] = struct{}{}
		}
		nextLevel := make(map[uint32]*big.Int, len(parentIdx))
		for p := range parentIdx {
			left := levelNodes[p<<1]
			if left == nil {
				left = emptySubtreeRoots[d]
			}
			right := levelNodes[(p<<1)|1]
			if right == nil {
				right = emptySubtreeRoots[d]
			}
			h, err := HashFields(TagL2Merkle, left, right)
			if err != nil {
				return siblings, err
			}
			if h.Cmp(emptySubtreeRoots[d+1]) != 0 {
				nextLevel[p] = h
			}
		}
		levelNodes = nextLevel
		curr >>= 1
	}
	return siblings, nil
}

func computeTxCommitment(
	from, to, feeCollector [crypto.AddressSize]byte,
	nonce, amount, gasFee, chainID uint64,
) (*big.Int, error) {
	fHi, fLo := AddressTo128Limbs(from)
	tHi, tLo := AddressTo128Limbs(to)
	cHi, cLo := AddressTo128Limbs(feeCollector)
	return HashFields(
		TagL2Tx,
		fHi, fLo, tHi, tLo,
		new(big.Int).SetUint64(nonce),
		new(big.Int).SetUint64(amount),
		new(big.Int).SetUint64(gasFee),
		cHi, cLo,
		new(big.Int).SetUint64(chainID),
	)
}

func appendBytesLengthPrefixed(buf []byte, b []byte) []byte {
	var lenB [4]byte
	binary.BigEndian.PutUint32(lenB[:], uint32(len(b))) // #nosec G115 -- caller enforces bounded slice lengths
	buf = append(buf, lenB[:]...)
	return append(buf, b...)
}
