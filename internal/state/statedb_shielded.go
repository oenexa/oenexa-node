package state

import (
	"errors"

	"github.com/oenexa/oenexa/internal/shielded"
)

// GetShieldedBalance returns the total nano-ONXC held in the shielded pool.
func (s *DB) GetShieldedBalance() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.shieldedPool
}

// CreditShieldedPool adds amount to the shielded pool.
func (s *DB) CreditShieldedPool(amount uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shieldedPool += amount
}

// DebitShieldedPool deducts amount from the shielded pool.
func (s *DB) DebitShieldedPool(amount uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shieldedPool < amount {
		return errors.New("insufficient shielded pool balance")
	}
	s.shieldedPool -= amount
	return nil
}

// HasNullifier returns true if the nullifier has already been spent.
func (s *DB) HasNullifier(nf [32]byte) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.nullifiers[nf]
}

// AddNullifier registers a nullifier as spent.
func (s *DB) AddNullifier(nf [32]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nullifiers[nf] {
		return errors.New("nullifier already spent")
	}
	s.nullifiers[nf] = true
	return nil
}

// RemoveNullifier unregisters a nullifier (used for rollback on failure).
func (s *DB) RemoveNullifier(nf [32]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.nullifiers, nf)
}

// AppendNoteCommitment adds a note commitment to the accumulator tree.
func (s *DB) AppendNoteCommitment(cm [32]byte) (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitmentTree.Append(cm)
}

// CommitmentTreeRoot returns the root of the shielded note commitment tree.
func (s *DB) CommitmentTreeRoot() [32]byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.commitmentTree.Root()
}

// CommitmentTree returns the commitment tree directly.
func (s *DB) CommitmentTree() *shielded.NoteCommitmentTree {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.commitmentTree
}

// ExportShieldedState returns an atomic snapshot of the shielded pool balance,
// spent nullifier keys, and ordered note commitments for persistence.
func (s *DB) ExportShieldedState() (pool uint64, nullifiers [][32]byte, commitments [][32]byte) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pool = s.shieldedPool
	if len(s.nullifiers) > 0 {
		nullifiers = make([][32]byte, 0, len(s.nullifiers))
		for nf := range s.nullifiers {
			nullifiers = append(nullifiers, nf)
		}
	}
	commitments = s.commitmentTree.Leaves()
	return pool, nullifiers, commitments
}

// LoadShieldedState hydrates shielded pool balance, spent nullifiers, and note commitments.
func (s *DB) LoadShieldedState(pool uint64, nullifiers [][32]byte, commitments [][32]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shieldedPool = pool
	s.nullifiers = make(map[[32]byte]bool, len(nullifiers))
	for _, nf := range nullifiers {
		s.nullifiers[nf] = true
	}
	tree := shielded.NewNoteCommitmentTree()
	for _, cm := range commitments {
		if _, err := tree.Append(cm); err != nil {
			return err
		}
	}
	s.commitmentTree = tree
	return nil
}
