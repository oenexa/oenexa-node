package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

func (s *Syncer) trySnapshotCatchup(startIdx int) bool {
	if s == nil || s.node == nil || s.engine == nil {
		return false
	}
	connPeers := s.node.ConnectedPeers()
	if len(connPeers) == 0 {
		return false
	}
	for i := 0; i < len(connPeers); i++ {
		pid := connPeers[(startIdx+i)%len(connPeers)]
		if err := s.SyncFromSnapshot(context.Background(), pid); err == nil {
			return true
		} else {
			log.Printf("[sync] snapshot catch-up from peer %s skipped: %v", pid, err)
		}
	}
	return false
}

// SyncFromSnapshot downloads, verifies (validator signature + full SMT/shielded StateRoot),
// and applies a state snapshot bundle from peer pid.
func (s *Syncer) SyncFromSnapshot(ctx context.Context, pid peer.ID) error {
	if s == nil || s.node == nil || s.engine == nil || s.st == nil {
		return errors.New("sync: snapshot sync dependencies not initialized")
	}
	localTip := s.engine.Height()

	raw, err := s.node.RequestSnapshot(ctx, pid)
	if err != nil {
		return fmt.Errorf("request snapshot: %w", err)
	}
	var bundle storage.StateSnapshotBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return fmt.Errorf("decode snapshot bundle: %w", err)
	}
	return s.ApplySnapshotBundle(&bundle, localTip)
}

// ApplySnapshotBundle cryptographically validates and commits a snapshot bundle onto local stores.
func (s *Syncer) ApplySnapshotBundle(bundle *storage.StateSnapshotBundle, localTip uint64) error {
	if bundle == nil || bundle.Block == nil {
		return errors.New("sync: nil snapshot bundle")
	}
	if bundle.Height <= localTip {
		return fmt.Errorf("sync: snapshot height %d not ahead of local height %d", bundle.Height, localTip)
	}

	s.mu.Lock()
	vs := s.vs
	dm := s.delegationMgr
	pool := s.pool
	stateStore := s.stateStore
	requireCert := s.requireCommitCert
	s.mu.Unlock()

	expectedChainID := s.effectiveChainID()
	verifyBlockFn := func(blk *core.Block) error {
		pubKey := s.validatorPub
		if vs != nil {
			val := vs.Get(blk.Header.ValidatorAddr)
			if val == nil || val.VotingPower == 0 || len(val.PublicKey) != crypto.PublicKeySize {
				return fmt.Errorf("snapshot block proposer %x unknown or jailed", blk.Header.ValidatorAddr[:4])
			}
			pubKey = val.PublicKey
		}
		if len(pubKey) != crypto.PublicKeySize {
			return errors.New("missing validator pubkey for snapshot verification")
		}
		if err := blk.VerifyValidatorSig(pubKey); err != nil {
			return err
		}
		// Never trust a single validator's signature on a multi-validator snapshot
		// when CommitVotes are present, when ConsensusSnapshot is supplied, or when
		// requireCommitCert is enabled.
		if vs != nil && (len(blk.CommitVotes) > 0 || ((requireCert || len(bundle.ConsensusSnapshot) > 0) && vs.Len() > 1)) {
			if err := consensus.VerifyCommitCertificate(vs, blk, expectedChainID); err != nil {
				return fmt.Errorf("snapshot BFT commit certificate failed: %w", err)
			}
		}
		return nil
	}

	prevVerifier := s.st.ShieldedVerifier()
	var snapState *state.DB
	var err error
	if stateStore != nil && s.store != nil {
		snapState, err = storage.ApplyVerifiedStateSnapshot(s.store, stateStore, bundle, verifyBlockFn)
	} else {
		snapState, err = storage.VerifyStateSnapshotBundle(bundle, verifyBlockFn)
		if err == nil && s.store != nil {
			if err = s.store.PutBlock(bundle.Block); err != nil {
				return err
			}
			if err = s.store.SetPrunedBelow(bundle.Block.Header.Height); err != nil {
				return err
			}
			if err = s.store.UpdateTip(bundle.Block.Header.Height, bundle.Block.Hash); err != nil {
				return err
			}
		}
	}
	if err != nil {
		return err
	}

	s.st.Apply(snapState)
	if prevVerifier != nil && s.st.ShieldedVerifier() == nil {
		s.st.SetShieldedVerifier(prevVerifier)
	}

	if len(bundle.ConsensusSnapshot) > 0 {
		if err := consensus.ApplyConsensusSnapshot(bundle.ConsensusSnapshot, vs, dm); err != nil {
			return fmt.Errorf("apply consensus snapshot: %w", err)
		}
	}
	if pool != nil {
		pool.PruneStale(s.st)
	}
	s.engine.InjectBlock(bundle.Block)
	log.Printf("[sync] fast-synced verified snapshot at height=%d root=%x", bundle.Height, bundle.StateRoot[:8])
	return nil
}
