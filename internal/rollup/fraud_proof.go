package rollup

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
	"github.com/oenexa/oenexa/internal/state"
)

// AccountWitness supplies an authenticated pre-state account record for fraud-proof verification.
type AccountWitness struct {
	Address [crypto.AddressSize]byte
	Exists  bool
	Account state.Account
}

// FraudProof contains minimal cryptographic SMT witnesses required for L1Bridge to
// deterministically replay a disputed batch from its PreRoot and prove invalid execution or PostRoot mismatch.
type FraudProof struct {
	BatchID      uint64
	Reason       string
	PreAccounts  []AccountWitness
	WitnessNodes [][]byte
}

func collectBatchTouchedAddresses(batch *Batch) ([][crypto.AddressSize]byte, map[[crypto.AddressSize]byte]bool) {
	seen := make(map[[crypto.AddressSize]byte]bool)
	var addrs [][crypto.AddressSize]byte
	addAddr := func(a [crypto.AddressSize]byte) {
		if !seen[a] {
			seen[a] = true
			addrs = append(addrs, a)
		}
	}
	for _, tx := range batch.Transactions {
		if tx != nil {
			addAddr(tx.From)
			addAddr(tx.To)
		}
	}
	if batch.FeeCollector != ([crypto.AddressSize]byte{}) {
		addAddr(batch.FeeCollector)
	}
	sort.Slice(addrs, func(i, j int) bool {
		return crypto.ToHex(addrs[i]) < crypto.ToHex(addrs[j])
	})
	return addrs, seen
}

// BuildFraudProof constructs a self-contained SMT witness bundle from preState (anchored at batch.PreRoot)
// so a verifier can submit it to L1Bridge.ChallengeBatchWithProof.
func BuildFraudProof(batch *Batch, preState *state.DB, reason string) (*FraudProof, error) {
	if batch == nil {
		return nil, errors.New("rollup fraud proof: batch cannot be nil")
	}
	if preState == nil {
		return nil, errors.New("rollup fraud proof: preState cannot be nil")
	}
	if strings.TrimSpace(reason) == "" {
		return nil, errors.New("rollup fraud proof: reason cannot be empty")
	}

	addrs, _ := collectBatchTouchedAddresses(batch)
	nodes, err := preState.CollectTrieWitnessNodes(addrs...)
	if err != nil {
		return nil, fmt.Errorf("collect trie witness nodes: %w", err)
	}

	preAccts := make([]AccountWitness, 0, len(addrs))
	for _, addr := range addrs {
		trieHash, err := preState.AccountCommitment(addr)
		if err != nil {
			return nil, fmt.Errorf("account trie lookup %x: %w", addr[:4], err)
		}
		acc := preState.GetAccount(addr)
		exists := trieHash != mpt.ZeroHashOf()
		aw := AccountWitness{
			Address: addr,
			Exists:  exists,
		}
		if acc != nil && exists {
			aw.Account = *acc.Clone()
		}
		preAccts = append(preAccts, aw)
	}

	return &FraudProof{
		BatchID:      batch.BatchID,
		Reason:       reason,
		PreAccounts:  preAccts,
		WitnessNodes: nodes,
	}, nil
}

// ChallengeBatchWithProof verifies a submitted FraudProof against the stored batch's
// PreRoot using authenticated Sparse Merkle Trie witnesses and deterministic L2 replay.
// Valid honest batches reject challenges cleanly without rollback.
func (b *L1Bridge) ChallengeBatchWithProof(proof *FraudProof) error {
	if b == nil || proof == nil {
		return errors.New("l1 bridge: fraud proof cannot be nil")
	}
	if strings.TrimSpace(proof.Reason) == "" {
		return errors.New("l1 bridge: empty challenge reason")
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if proof.BatchID == 0 || proof.BatchID > b.lastBatchID {
		return errors.New("l1 bridge: unknown batch ID")
	}
	if proof.BatchID <= b.finalizedID {
		return errors.New("l1 bridge: cannot challenge already finalized batch")
	}
	target, ok := b.batchHistory[proof.BatchID]
	if !ok || target == nil {
		return errors.New("l1 bridge: batch missing")
	}
	accAt := b.acceptedAtL1[proof.BatchID]
	if b.challengeWindow == 0 || b.l1Block >= accAt+b.challengeWindow {
		return errors.New("l1 bridge: challenge window elapsed")
	}

	fraudProven, err := verifyBatchFraud(target, proof)
	if err != nil {
		return err
	}
	if !fraudProven {
		return errors.New("l1 bridge: fraud proof rejected — batch state transition verified valid")
	}

	b.rollbackFromBatchLocked(proof.BatchID, target.PreRoot)
	return nil
}

func verifyBatchFraud(target *Batch, proof *FraudProof) (bool, error) {
	verifyTrie, err := mpt.NewWitnessTrie(target.PreRoot, proof.WitnessNodes)
	if err != nil {
		return false, fmt.Errorf("l1 bridge: invalid SMT witness nodes: %w", err)
	}

	requiredAddrs, requiredMap := collectBatchTouchedAddresses(target)
	witnessed := make(map[[crypto.AddressSize]byte]AccountWitness, len(proof.PreAccounts))
	for _, aw := range proof.PreAccounts {
		if _, dup := witnessed[aw.Address]; dup {
			return false, errors.New("l1 bridge: duplicate pre-state account witness")
		}
		if !requiredMap[aw.Address] {
			return false, fmt.Errorf("l1 bridge: unexpected untouched account witness %x", aw.Address[:4])
		}
		trieHash, gErr := verifyTrie.Get(aw.Address)
		if gErr != nil {
			return false, fmt.Errorf("l1 bridge: incomplete SMT proof for %x: %w", aw.Address[:4], gErr)
		}
		if aw.Exists {
			if trieHash == mpt.ZeroHashOf() {
				return false, fmt.Errorf("l1 bridge: account %x claimed present but absent at PreRoot", aw.Address[:4])
			}
			expected := mpt.EncodeAccountHash(aw.Account.Nonce, aw.Account.Balance, aw.Account.CodeHash, aw.Account.StorageRoot)
			if expected != trieHash {
				return false, fmt.Errorf("l1 bridge: account %x witness commitment mismatch against PreRoot", aw.Address[:4])
			}
		} else {
			if trieHash != mpt.ZeroHashOf() {
				return false, fmt.Errorf("l1 bridge: account %x claimed absent but present at PreRoot", aw.Address[:4])
			}
			if aw.Account.Nonce != 0 || aw.Account.Balance != 0 ||
				aw.Account.CodeHash != crypto.ZeroHash || aw.Account.StorageRoot != crypto.ZeroHash {
				return false, fmt.Errorf("l1 bridge: non-zero fields on absent account witness %x", aw.Address[:4])
			}
		}
		witnessed[aw.Address] = aw
	}
	for _, addr := range requiredAddrs {
		if _, present := witnessed[addr]; !present {
			return false, fmt.Errorf("l1 bridge: missing pre-state witness for %x", addr[:4])
		}
	}

	if len(target.Transactions) == 0 {
		return target.PostRoot != target.PreRoot, nil
	}

	replayState := make(map[[crypto.AddressSize]byte]*state.Account, len(witnessed))
	modified := make(map[[crypto.AddressSize]byte]bool, len(witnessed))
	for addr, aw := range witnessed {
		if aw.Exists {
			accCopy := aw.Account
			replayState[addr] = &accCopy
		} else {
			replayState[addr] = &state.Account{}
		}
	}

	getAcct := func(a [crypto.AddressSize]byte) *state.Account {
		if acc, ok := replayState[a]; ok && acc != nil {
			return acc.Clone()
		}
		return &state.Account{}
	}
	setAcct := func(a [crypto.AddressSize]byte, acc *state.Account) {
		replayState[a] = acc.Clone()
		modified[a] = true
	}

	for _, tx := range target.Transactions {
		if execErr := executeL2Transfer(getAcct, setAcct, tx, target.FeeCollector); execErr != nil {
			// Invalid L2 tx execution against a verified pre-state proves the batch is fraudulent.
			return true, nil //nolint:nilerr // execution failure is positive fraud evidence, not a verifier error
		}
	}

	for _, addr := range requiredAddrs {
		if !modified[addr] {
			continue
		}
		acc := replayState[addr]
		valHash := mpt.EncodeAccountHash(acc.Nonce, acc.Balance, acc.CodeHash, acc.StorageRoot)
		if err := verifyTrie.Update(addr, valHash); err != nil {
			return false, fmt.Errorf("l1 bridge: incomplete post-state SMT witness for %x: %w", addr[:4], err)
		}
	}

	return verifyTrie.Root() != target.PostRoot, nil
}
