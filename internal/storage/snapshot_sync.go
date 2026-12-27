package storage

import (
	"errors"
	"fmt"
	"sort"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
	"github.com/oenexa/oenexa/internal/state"
)

// SnapshotBundleVersion identifies the verifiable state-snapshot wire schema.
const SnapshotBundleVersion uint32 = 1

// SnapshotAccount pairs a deterministic account address with its state record.
type SnapshotAccount struct {
	Address [crypto.AddressSize]byte `json:"address"`
	Account *state.Account           `json:"account"`
}

// SnapshotCode stores deployed contract WASM bytecode verified by SHA-3-256 hash.
type SnapshotCode struct {
	CodeHash [crypto.HashSize]byte `json:"code_hash"`
	Bytecode []byte                `json:"bytecode"`
}

// SnapshotTrieLeaf preserves non-account SMT leaves (such as contract storage slots).
type SnapshotTrieLeaf struct {
	Key       [crypto.HashSize]byte `json:"key"`
	ValueHash [crypto.HashSize]byte `json:"value_hash"`
}

// StateSnapshotBundle contains a complete cryptographically verifiable chain tip state snapshot.
type StateSnapshotBundle struct {
	Version           uint32                `json:"version"`
	Height            uint64                `json:"height"`
	Block             *core.Block           `json:"block"`
	StateRoot         [crypto.HashSize]byte `json:"state_root"`
	Accounts          []SnapshotAccount     `json:"accounts"`
	Bytecodes         []SnapshotCode        `json:"bytecodes,omitempty"`
	StorageLeaves     []SnapshotTrieLeaf    `json:"storage_leaves,omitempty"`
	ShieldedPool      uint64                `json:"shielded_pool"`
	Nullifiers        [][32]byte            `json:"nullifiers,omitempty"`
	Commitments       [][32]byte            `json:"commitments,omitempty"`
	ConsensusSnapshot []byte                `json:"consensus_snapshot,omitempty"`
}

// ExportStateSnapshot extracts a verifiable snapshot bundle anchored to the persisted chain tip.
func ExportStateSnapshot(bs *BlockStore, ss *StateStore) (*StateSnapshotBundle, error) {
	if bs == nil || ss == nil {
		return nil, errors.New("snapshot export requires both blockStore and stateStore")
	}
	tipH, tipHash, err := bs.GetTip()
	if err != nil {
		return nil, fmt.Errorf("snapshot export tip: %w", err)
	}
	blk, err := bs.GetBlock(tipHash)
	if err != nil {
		return nil, fmt.Errorf("snapshot export tip block %d: %w", tipH, err)
	}

	st, err := ss.LoadState()
	if err != nil {
		return nil, fmt.Errorf("snapshot export state: %w", err)
	}

	var accounts []SnapshotAccount
	acctSet := make(map[[crypto.AddressSize]byte]bool)
	if err := ss.db.IterPrefix(keyPrefixAccount, func(key, val []byte) error {
		if len(key) != len(keyPrefixAccount)+crypto.AddressSize {
			return fmt.Errorf("corrupt account key length %d", len(key))
		}
		var addr [crypto.AddressSize]byte
		copy(addr[:], key[len(keyPrefixAccount):])
		acc, decErr := decodeAccount(val)
		if decErr != nil {
			return decErr
		}
		acctSet[addr] = true
		accounts = append(accounts, SnapshotAccount{Address: addr, Account: acc})
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Slice(accounts, func(i, j int) bool {
		return crypto.ToHex(accounts[i].Address) < crypto.ToHex(accounts[j].Address)
	})

	var bytecodes []SnapshotCode
	if err := ss.db.IterPrefix(keyPrefixCode, func(key, val []byte) error {
		if len(key) != len(keyPrefixCode)+crypto.HashSize {
			return fmt.Errorf("corrupt code key length %d", len(key))
		}
		var ch [crypto.HashSize]byte
		copy(ch[:], key[len(keyPrefixCode):])
		cp := make([]byte, len(val))
		copy(cp, val)
		bytecodes = append(bytecodes, SnapshotCode{CodeHash: ch, Bytecode: cp})
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Slice(bytecodes, func(i, j int) bool {
		return crypto.ToHex(bytecodes[i].CodeHash) < crypto.ToHex(bytecodes[j].CodeHash)
	})

	storageLeaves, err := collectNonAccountTrieLeaves(ss, acctSet)
	if err != nil {
		return nil, err
	}

	poolBal, nullifiers, commitments := st.ExportShieldedState()
	consSnap, err := ss.LoadConsensusSnapshot()
	if err != nil {
		return nil, err
	}

	return &StateSnapshotBundle{
		Version:           SnapshotBundleVersion,
		Height:            tipH,
		Block:             blk,
		StateRoot:         blk.Header.StateRoot,
		Accounts:          accounts,
		Bytecodes:         bytecodes,
		StorageLeaves:     storageLeaves,
		ShieldedPool:      poolBal,
		Nullifiers:        nullifiers,
		Commitments:       commitments,
		ConsensusSnapshot: consSnap,
	}, nil
}

func collectNonAccountTrieLeaves(ss *StateStore, acctSet map[[crypto.AddressSize]byte]bool) ([]SnapshotTrieLeaf, error) {
	backend := &levelDBBackend{db: ss.db}
	root, err := mpt.LoadRoot(backend)
	if err != nil || root == crypto.ZeroHash {
		return nil, err
	}

	var leaves []SnapshotTrieLeaf
	visited := make(map[[crypto.HashSize]byte]bool)
	stack := [][crypto.HashSize]byte{root}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == crypto.ZeroHash || visited[cur] {
			continue
		}
		visited[cur] = true

		key := make([]byte, 2+crypto.HashSize)
		copy(key, "t:")
		copy(key[2:], cur[:])
		enc, err := ss.db.Get(key)
		if err != nil {
			return nil, fmt.Errorf("read trie node %x: %w", cur[:4], err)
		}
		if len(enc) != 1+crypto.HashSize*2 {
			continue
		}
		switch enc[0] {
		case 0x01: // leaf: type(1) + key(32) + valHash(32)
			var leafKey, valHash [crypto.HashSize]byte
			copy(leafKey[:], enc[1:1+crypto.HashSize])
			copy(valHash[:], enc[1+crypto.HashSize:])
			if !acctSet[leafKey] {
				leaves = append(leaves, SnapshotTrieLeaf{Key: leafKey, ValueHash: valHash})
			}
		case 0x02: // branch: type(1) + left(32) + right(32)
			var left, right [crypto.HashSize]byte
			copy(left[:], enc[1:1+crypto.HashSize])
			copy(right[:], enc[1+crypto.HashSize:])
			if right != crypto.ZeroHash {
				stack = append(stack, right)
			}
			if left != crypto.ZeroHash {
				stack = append(stack, left)
			}
		}
	}
	sort.Slice(leaves, func(i, j int) bool {
		return crypto.ToHex(leaves[i].Key) < crypto.ToHex(leaves[j].Key)
	})
	return leaves, nil
}

// VerifyStateSnapshotBundle validates block header, optional proposer signature,
// contract bytecode integrity, and reconstructs the exact SMT + shielded StateRoot
// deterministically in memory before permitting persistence.
func VerifyStateSnapshotBundle(
	bundle *StateSnapshotBundle,
	verifyBlockFn func(*core.Block) error,
) (*state.DB, error) {
	if bundle == nil || bundle.Block == nil {
		return nil, errors.New("snapshot: nil bundle or block")
	}
	if bundle.Version != SnapshotBundleVersion {
		return nil, fmt.Errorf("snapshot: unsupported bundle version %d", bundle.Version)
	}
	if bundle.Block.Header.Height != bundle.Height {
		return nil, fmt.Errorf("snapshot: block height %d != bundle height %d", bundle.Block.Header.Height, bundle.Height)
	}
	if err := bundle.Block.ValidateBasic(); err != nil {
		return nil, fmt.Errorf("snapshot: invalid block header: %w", err)
	}
	if bundle.Block.Header.StateRoot != bundle.StateRoot {
		return nil, errors.New("snapshot: block state_root mismatches bundle state_root")
	}
	if verifyBlockFn != nil {
		if err := verifyBlockFn(bundle.Block); err != nil {
			return nil, fmt.Errorf("snapshot: block consensus validation failed: %w", err)
		}
	}

	checkSt := state.NewStateDB()
	codeMap := make(map[[crypto.HashSize]byte][]byte, len(bundle.Bytecodes))
	for _, c := range bundle.Bytecodes {
		if len(c.Bytecode) == 0 {
			return nil, errors.New("snapshot: empty contract bytecode entry")
		}
		if crypto.Hash256(c.Bytecode) != c.CodeHash {
			return nil, fmt.Errorf("snapshot: bytecode hash mismatch for %x", c.CodeHash[:4])
		}
		if _, dup := codeMap[c.CodeHash]; dup {
			return nil, fmt.Errorf("snapshot: duplicate bytecode entry %x", c.CodeHash[:4])
		}
		codeMap[c.CodeHash] = c.Bytecode
		checkSt.SetCode(c.CodeHash, c.Bytecode)
	}

	seenAccts := make(map[[crypto.AddressSize]byte]bool, len(bundle.Accounts))
	for _, entry := range bundle.Accounts {
		if entry.Account == nil {
			return nil, errors.New("snapshot: nil account entry")
		}
		if seenAccts[entry.Address] {
			return nil, fmt.Errorf("snapshot: duplicate account entry %x", entry.Address[:4])
		}
		seenAccts[entry.Address] = true
		if entry.Account.CodeHash != crypto.ZeroHash {
			if _, ok := codeMap[entry.Account.CodeHash]; !ok {
				return nil, fmt.Errorf("snapshot: missing bytecode %x for contract account %x", entry.Account.CodeHash[:4], entry.Address[:4])
			}
		}
		checkSt.SetAccount(entry.Address, entry.Account)
	}

	for _, leaf := range bundle.StorageLeaves {
		if err := checkSt.ImportRawTrieLeaf(leaf.Key, leaf.ValueHash); err != nil {
			return nil, fmt.Errorf("snapshot: import trie leaf: %w", err)
		}
	}
	if err := checkSt.LoadShieldedState(bundle.ShieldedPool, bundle.Nullifiers, bundle.Commitments); err != nil {
		return nil, fmt.Errorf("snapshot: load shielded state: %w", err)
	}

	computed := checkSt.PreviewRoot()
	if computed != bundle.StateRoot {
		return nil, fmt.Errorf("snapshot: computed state root %x mismatches block header %x", computed[:8], bundle.StateRoot[:8])
	}
	return checkSt, nil
}

// ApplyVerifiedStateSnapshot verifies bundle cryptographically and persists it atomically into bs and ss.
func ApplyVerifiedStateSnapshot(
	bs *BlockStore,
	ss *StateStore,
	bundle *StateSnapshotBundle,
	verifyBlockFn func(*core.Block) error,
) (*state.DB, error) {
	if bs == nil || ss == nil {
		return nil, errors.New("snapshot apply requires both blockStore and stateStore")
	}
	if _, err := VerifyStateSnapshotBundle(bundle, verifyBlockFn); err != nil {
		return nil, err
	}

	// Purge pre-existing account, code, trie, and shielded keys atomically before
	// hydrating the verified snapshot so stale state or nullifiers cannot survive fast sync.
	if err := clearPersistedStateForSnapshot(ss); err != nil {
		return nil, fmt.Errorf("snapshot apply clear prior state: %w", err)
	}

	targetSt, err := ss.LoadState()
	if err != nil {
		return nil, fmt.Errorf("snapshot apply load clean state: %w", err)
	}
	for _, entry := range bundle.Accounts {
		targetSt.SetAccount(entry.Address, entry.Account)
	}
	for _, c := range bundle.Bytecodes {
		targetSt.SetCode(c.CodeHash, c.Bytecode)
	}
	for _, leaf := range bundle.StorageLeaves {
		if err := targetSt.ImportRawTrieLeaf(leaf.Key, leaf.ValueHash); err != nil {
			return nil, err
		}
	}
	if err := targetSt.LoadShieldedState(bundle.ShieldedPool, bundle.Nullifiers, bundle.Commitments); err != nil {
		return nil, err
	}
	if root := targetSt.PreviewRoot(); root != bundle.StateRoot {
		return nil, fmt.Errorf("snapshot apply root mismatch against clean state (%x != %x)", root[:8], bundle.StateRoot[:8])
	}

	if err := bs.PutBlock(bundle.Block); err != nil {
		return nil, fmt.Errorf("snapshot apply persist tip block: %w", err)
	}
	if err := ss.SaveState(targetSt); err != nil {
		return nil, fmt.Errorf("snapshot apply save state: %w", err)
	}
	if len(bundle.ConsensusSnapshot) > 0 {
		if err := ss.SaveConsensusSnapshot(bundle.ConsensusSnapshot); err != nil {
			return nil, fmt.Errorf("snapshot apply save consensus: %w", err)
		}
	}
	if err := bs.SetPrunedBelow(bundle.Block.Header.Height); err != nil {
		return nil, fmt.Errorf("snapshot apply mark pruned boundary: %w", err)
	}
	if err := bs.UpdateTip(bundle.Block.Header.Height, bundle.Block.Hash); err != nil {
		return nil, fmt.Errorf("snapshot apply update tip: %w", err)
	}
	return targetSt, nil
}

func clearPersistedStateForSnapshot(ss *StateStore) error {
	prefixes := [][]byte{
		keyPrefixAccount,
		keyPrefixAccountByHash,
		keyPrefixCode,
		[]byte("t:"),
		[]byte("s:"),
	}
	batch := ss.db.NewBatch()
	for _, p := range prefixes {
		if err := ss.db.IterPrefix(p, func(key, _ []byte) error {
			k := make([]byte, len(key))
			copy(k, key)
			batch.Delete(k)
			return nil
		}); err != nil {
			return err
		}
	}
	return ss.db.WriteSync(batch)
}
