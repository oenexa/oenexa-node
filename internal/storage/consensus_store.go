package storage

import (
	"errors"
	"fmt"

	"github.com/syndtr/goleveldb/leveldb"
)

var keyConsensusSnapshot = []byte("vset:state")

// SaveConsensusSnapshot persists the serialized ValidatorSet and DelegationManager state
// with fsync durability without altering account/trie root prefixes.
func (s *StateStore) SaveConsensusSnapshot(data []byte) error {
	if s == nil || s.db == nil {
		return nil
	}
	if err := s.db.PutSync(keyConsensusSnapshot, data); err != nil {
		return fmt.Errorf("state store save consensus snapshot: %w", err)
	}
	return nil
}

// LoadConsensusSnapshot loads persisted ValidatorSet and DelegationManager bytes from disk,
// returning (nil, nil) cleanly when no snapshot has been stored yet.
func (s *StateStore) LoadConsensusSnapshot() ([]byte, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	raw, err := s.db.Get(keyConsensusSnapshot)
	if err != nil {
		if errors.Is(err, leveldb.ErrNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("state store load consensus snapshot: %w", err)
	}
	return raw, nil
}
