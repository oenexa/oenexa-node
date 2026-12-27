package consensus

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

var (
	blockInterval = BlockInterval
	applyTxFunc   = state.ApplyTransaction
	newBlockFunc  = core.NewBlock
)

// SetBlockTiming configures per-engine consensus tick and view-change timeout durations.
func (e *Engine) SetBlockTiming(interval, roundTimeout time.Duration) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if interval > 0 {
		e.blockInterval = interval
	}
	if roundTimeout > 0 {
		e.roundTimeout = roundTimeout
	}
}

func (e *Engine) effectiveBlockInterval() time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.blockInterval > 0 {
		return e.blockInterval
	}
	return blockInterval
}

func (e *Engine) effectiveRoundTimeoutLocked() time.Duration {
	if e.roundTimeout > 0 {
		return e.roundTimeout
	}
	return RoundTimeout
}

func (e *Engine) produceBlock(_ context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.roundStartedAt.IsZero() {
		e.roundStartedAt = time.Now()
	} else if time.Since(e.roundStartedAt) >= e.effectiveRoundTimeoutLocked() && e.step != StepCommit {
		e.advanceRoundLocked()
	}

	height := e.heightLocked()
	proposer := e.validatorSet.ProposerForRound(height, e.round)
	if proposer == nil || proposer.VotingPower == 0 || proposer.Address != e.validatorAddr {
		return nil
	}
	if e.step != StepPropose {
		return nil
	}

	// Tendermint liveness: if any polka-backed validBlock exists for this height
	// (even if originally proposed by another validator that subsequently crashed),
	// re-propose it so locked validators can converge and commit. Otherwise reuse
	// any prior own proposal for this height instead of minting a conflicting hash.
	var blk *core.Block
	if candidate := e.validBlock; candidate != nil && candidate.Header.Height == height {
		blk = candidate
	} else if e.proposal != nil && e.proposal.Header.Height == height && e.proposal.Header.ValidatorAddr == e.validatorAddr {
		blk = e.proposal
	} else if e.lastOwnProposal != nil && e.lastOwnProposal.Header.Height == height && e.lastOwnProposal.Header.ValidatorAddr == e.validatorAddr {
		blk = e.lastOwnProposal
	}
	if blk == nil {
		var err error
		var newState *state.DB
		var txRes []*state.TxResult
		blk, newState, txRes, err = e.buildBlockWithResults(height)
		if err != nil {
			return fmt.Errorf("buildBlock: %w", err)
		}
		e.proposal = blk
		e.proposalState = newState
		e.proposalResults = txRes
		e.lastOwnProposal = blk
	} else if e.proposal != blk || e.proposalState == nil {
		snap, res, err := e.replayProposalStateWithResultsLocked(blk)
		if err != nil {
			return fmt.Errorf("replay proposal: %w", err)
		}
		e.proposal = blk
		e.proposalState = snap
		e.proposalResults = res
	}
	if e.heightProposals == nil {
		e.heightProposals = make(map[[crypto.HashSize]byte]*core.Block)
	}
	e.heightProposals[blk.Hash] = blk
	e.step = StepPrevote

	log.Printf("[consensus] Proposing block %d (%x)", height, blk.Hash[:4])
	if e.OnBlockBroadcast != nil {
		e.OnBlockBroadcast(blk)
	}
	// Preserve Tendermint locking: never prevote against our locked block unless unlocked by a newer polka.
	voteHash := blk.Hash
	if e.lockedBlock != nil && e.lockedBlock.Hash != blk.Hash && !e.hasPolkaSinceLocked(blk.Hash) {
		voteHash = crypto.ZeroHash
	}
	e.castVoteLocked(VotePrevote, height, voteHash)
	return nil
}

// PendingEvidence returns currently buffered, unapplied equivocation proofs in deterministic order.
func (e *Engine) PendingEvidence() []core.EquivocationEvidence {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.collectEvidenceLocked()
}

func (e *Engine) collectEvidenceLocked() []core.EquivocationEvidence {
	if len(e.pendingEvidence) == 0 {
		return nil
	}
	keys := make([]string, 0, len(e.pendingEvidence))
	for k := range e.pendingEvidence {
		if !e.appliedEvidence[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) > MaxEvidencePerBlock {
		keys = keys[:MaxEvidencePerBlock]
	}
	out := make([]core.EquivocationEvidence, 0, len(keys))
	for _, k := range keys {
		out = append(out, e.pendingEvidence[k])
	}
	return out
}

func (e *Engine) verifyEvidenceLocked(ev core.EquivocationEvidence, currentHeight uint64) error {
	if ev.HashA == ev.HashB {
		return errors.New("equivocation hashes are identical")
	}
	if ev.Height == 0 || ev.Height > currentHeight {
		return fmt.Errorf("invalid evidence height %d", ev.Height)
	}
	if !e.validatorSet.Contains(ev.Voter) {
		return errors.New("evidence voter not in validator set")
	}
	if e.appliedEvidence[EvidenceKey(ev)] {
		return errors.New("duplicate equivocation evidence already applied")
	}
	chainID := e.effectiveChainIDLocked()
	vA := &Vote{
		ChainID:   chainID,
		Type:      ev.VoteType,
		Height:    ev.Height,
		Round:     ev.Round,
		BlockHash: ev.HashA,
		Voter:     ev.Voter,
		PublicKey: ev.PublicKey,
		Signature: ev.SigA,
	}
	vB := &Vote{
		ChainID:   chainID,
		Type:      ev.VoteType,
		Height:    ev.Height,
		Round:     ev.Round,
		BlockHash: ev.HashB,
		Voter:     ev.Voter,
		PublicKey: ev.PublicKey,
		Signature: ev.SigB,
	}
	if err := vA.VerifyForChain(chainID); err != nil {
		return fmt.Errorf("invalid evidence vote A: %w", err)
	}
	if err := vB.VerifyForChain(chainID); err != nil {
		return fmt.Errorf("invalid evidence vote B: %w", err)
	}
	return nil
}

func applyEvidenceSlashing(st *state.DB, evidence []core.EquivocationEvidence) {
	if st == nil || len(evidence) == 0 {
		return
	}
	seenVoter := make(map[[crypto.AddressSize]byte]bool, len(evidence))
	for _, ev := range evidence {
		if seenVoter[ev.Voter] {
			continue
		}
		seenVoter[ev.Voter] = true
		acc := st.GetAccount(ev.Voter)
		if acc != nil && acc.Balance > 0 {
			penalty := acc.Balance / 10
			acc.Balance -= penalty
			st.SetAccount(ev.Voter, acc)
		}
	}
}

func (e *Engine) commit(blk *core.Block, snap *state.DB) error {
	return e.commitWithResultsLocked(blk, snap, nil)
}

func (e *Engine) commitWithResultsLocked(blk *core.Block, snap *state.DB, results []*state.TxResult) error {
	var rollbackSnap *state.DB
	if e.OnBlockCommitted != nil && e.state != nil {
		rollbackSnap = e.state.Snapshot()
	}
	e.state.Apply(snap)

	if e.OnBlockCommitted != nil {
		if err := e.OnBlockCommitted(blk, results); err != nil {
			if rollbackSnap != nil {
				e.state.Apply(rollbackSnap)
			}
			return err
		}
	}

	for _, ev := range blk.Evidence {
		k := EvidenceKey(ev)
		if !e.appliedEvidence[k] {
			e.validatorSet.SlashOnce(k, ev.Voter, 1)
			e.appliedEvidence[k] = true
			delete(e.pendingEvidence, k)
		}
	}

	if e.pool != nil {
		e.pool.PurgeCommitted(blk.Txs)
		e.pool.PruneStale(e.state)
	}
	e.appendChainLocked(blk)

	reward := core.BlockReward(blk.Header.Height)
	log.Printf("[consensus] block height=%d hash=%s txs=%d gas=%d baseFee=%d burned=%d nano-ONXC reward=%d ONXC",
		blk.Header.Height,
		crypto.ToHex(blk.Hash)[:16]+"…",
		len(blk.Txs),
		blk.Header.GasUsed,
		blk.Header.BaseFee,
		blk.Header.BurnedFees,
		reward/core.OneONXC,
	)

	select {
	case e.commitCh <- blk:
	default:
	}

	if e.upgradeMgr != nil {
		e.upgradeMgr.OnBlock(blk.Header.Height)
	}
	return nil
}

// Commit finalizes a block: applies state, purges mempool, appends to chain. Exported for tests and tooling.
func (e *Engine) Commit(blk *core.Block, snap *state.DB) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.commit(blk, snap)
}

// CommitWithResults finalizes a block together with the execution results returned
// by BuildBlockWithResults, so persistence hooks can store accurate receipts.
func (e *Engine) CommitWithResults(blk *core.Block, snap *state.DB, results []*state.TxResult) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.commitWithResultsLocked(blk, snap, results)
}
