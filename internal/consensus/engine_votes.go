package consensus

import (
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// ProcessVote validates and tallies a BFT vote within its explicit round.
func (e *Engine) ProcessVote(v *Vote) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if err := v.VerifyForChain(e.effectiveChainIDLocked()); err != nil {
		return err
	}

	height := e.heightLocked()
	if v.Height != height {
		return nil
	}
	if !e.validatorSet.Contains(v.Voter) {
		return errors.New("vote from non-validator")
	}

	voterHex := crypto.ToHex(v.Voter)
	hash := v.BlockHash

	votesByRound := e.prevotes
	if v.Type == VotePrecommit {
		votesByRound = e.precommits
	}
	roundVotes := votesByRound[v.Round]
	for otherHash, voterVotes := range roundVotes {
		if otherHash != hash {
			if existingVote, exists := voterVotes[voterHex]; exists {
				ev := core.EquivocationEvidence{
					Height:    v.Height,
					Round:     v.Round,
					VoteType:  v.Type,
					Voter:     v.Voter,
					PublicKey: append([]byte(nil), v.PublicKey...),
					HashA:     existingVote.BlockHash,
					SigA:      append([]byte(nil), existingVote.Signature...),
					HashB:     v.BlockHash,
					SigB:      append([]byte(nil), v.Signature...),
				}
				key := EvidenceKey(ev)
				if !e.appliedEvidence[key] {
					e.pendingEvidence[key] = ev
				}
				log.Printf("[consensus] SECURITY ALERT: Equivocation detected from validator %s at height %d round %d; queued evidence for deterministic block commit.",
					voterHex, v.Height, v.Round)
				return fmt.Errorf("equivocation detected from validator %s", voterHex)
			}
		}
	}

	if votesByRound[v.Round] == nil {
		votesByRound[v.Round] = make(map[[crypto.HashSize]byte]map[string]*Vote)
	}
	if votesByRound[v.Round][hash] == nil {
		votesByRound[v.Round][hash] = make(map[string]*Vote)
	}
	votesByRound[v.Round][hash][voterHex] = v

	switch v.Type {
	case VotePrevote:
		e.maybeAdoptCachedProposalLocked(height, v)
		e.checkPrevoteQuorumLocked(height, v.Round, hash)
	case VotePrecommit:
		e.checkPrecommitQuorumLocked(height, v.Round, hash)
	}
	if v.Round > e.round && e.step < StepCommit {
		e.maybeSkipToHigherRoundLocked(v.Round)
	}
	return nil
}

func (e *Engine) maybeAdoptCachedProposalLocked(height uint64, v *Vote) {
	if v.Round != e.round || e.step > StepPropose || e.proposal != nil || v.BlockHash == crypto.ZeroHash {
		return
	}
	blk := e.heightProposals[v.BlockHash]
	if blk == nil || blk.Header.Height != height {
		return
	}
	proposer := e.validatorSet.ProposerForRound(height, e.round)
	if proposer == nil || proposer.VotingPower == 0 || blk.Header.ValidatorAddr != proposer.Address {
		return
	}
	if v.Voter != proposer.Address {
		return
	}
	if e.lockedBlock != nil && e.lockedBlock.Hash != blk.Hash && !e.hasPolkaSinceLocked(blk.Hash) {
		return
	}
	snap, res, err := e.replayProposalStateWithResultsLocked(blk)
	if err != nil {
		return
	}
	e.proposal = blk
	e.proposalState = snap
	e.proposalResults = res
	e.step = StepPrevote
	e.castVoteLocked(VotePrevote, height, blk.Hash)
}

func (e *Engine) maybeSkipToHigherRoundLocked(targetRound uint32) {
	if e.validatorSet == nil || targetRound <= e.round || e.step >= StepCommit {
		return
	}
	voters := make([][crypto.AddressSize]byte, 0, 8)
	for _, votesByHash := range []map[[crypto.HashSize]byte]map[string]*Vote{
		e.prevotes[targetRound],
		e.precommits[targetRound],
	} {
		for _, byVoter := range votesByHash {
			for _, vote := range byVoter {
				voters = append(voters, vote.Voter)
			}
		}
	}
	if e.validatorSet.HasOneThirdPlusPower(voters) {
		e.advanceToRoundLocked(targetRound)
	}
}

func (e *Engine) castVoteLocked(voteType uint8, height uint64, hash [crypto.HashSize]byte) {
	// Non-validator observer nodes and jailed (0-power) validators must not cast BFT votes.
	if e.validatorSet != nil {
		if self := e.validatorSet.Get(e.validatorAddr); self == nil || self.VotingPower == 0 {
			return
		}
	}
	v := &Vote{
		ChainID:   e.effectiveChainIDLocked(),
		Type:      voteType,
		Height:    height,
		Round:     e.round,
		BlockHash: hash,
		Voter:     e.validatorAddr,
		PublicKey: e.validatorPub,
	}

	if e.signer != nil {
		if err := e.signer.SignVote(v); err != nil {
			log.Printf("[consensus] signer error: %v", err)
			return
		}
	} else if err := v.Sign(e.validatorPriv); err != nil {
		log.Printf("[consensus] local sign vote error: %v", err)
		return
	}

	votesByRound := e.prevotes
	if voteType == VotePrecommit {
		votesByRound = e.precommits
	}
	if votesByRound[e.round] == nil {
		votesByRound[e.round] = make(map[[crypto.HashSize]byte]map[string]*Vote)
	}
	if votesByRound[e.round][hash] == nil {
		votesByRound[e.round][hash] = make(map[string]*Vote)
	}
	votesByRound[e.round][hash][crypto.ToHex(e.validatorAddr)] = v

	if e.OnVoteBroadcast != nil {
		e.OnVoteBroadcast(v)
	}

	if voteType == VotePrevote {
		e.checkPrevoteQuorumLocked(height, e.round, hash)
	} else {
		e.checkPrecommitQuorumLocked(height, e.round, hash)
	}
}

func (e *Engine) hasVoteQuorumLocked(votes map[string]*Vote) bool {
	if len(votes) == 0 {
		return false
	}
	voters := make([][crypto.AddressSize]byte, 0, len(votes))
	for _, vote := range votes {
		voters = append(voters, vote.Voter)
	}
	return e.validatorSet.HasQuorum(voters)
}

func (e *Engine) checkPrevoteQuorumLocked(height uint64, round uint32, hash [crypto.HashSize]byte) {
	roundMap := e.prevotes[round]
	if roundMap == nil {
		return
	}
	votes := roundMap[hash]
	if !e.hasVoteQuorumLocked(votes) {
		return
	}
	blk := e.proposal
	if blk == nil || blk.Hash != hash {
		blk = e.heightProposals[hash]
	}
	if blk != nil && hash != crypto.ZeroHash && int64(round) > e.validRound {
		e.validRound = int64(round)
		e.validBlock = blk
	}
	if round != e.round || e.step >= StepPrecommit {
		return
	}
	if hash != crypto.ZeroHash && blk != nil {
		e.proposal = blk
		e.lockedRound = int64(round)
		e.lockedBlock = blk
		e.step = StepPrecommit
		e.castVoteLocked(VotePrecommit, height, hash)
		return
	}
	// Never cast a non-nil precommit for an unreceived or non-matching block hash
	// without setting Tendermint locks; emit a nil precommit instead.
	e.step = StepPrecommit
	e.castVoteLocked(VotePrecommit, height, crypto.ZeroHash)
}

func (e *Engine) checkPrecommitQuorumLocked(height uint64, round uint32, hash [crypto.HashSize]byte) {
	if e.step >= StepCommit || hash == crypto.ZeroHash {
		return
	}
	roundMap := e.precommits[round]
	if roundMap == nil {
		return
	}
	quorumVotes := roundMap[hash]
	if !e.hasVoteQuorumLocked(quorumVotes) {
		return
	}
	blk := e.proposal
	stateToCommit := e.proposalState
	resultsToCommit := e.proposalResults
	if blk == nil || blk.Hash != hash {
		blk = e.heightProposals[hash]
		stateToCommit = nil
		resultsToCommit = nil
	}
	if blk == nil {
		return
	}

	prevStep := e.step
	e.step = StepCommit
	log.Printf("[consensus] Quorum reached for block %d. Committing.", height)

	if stateToCommit == nil {
		replayed, replayedRes, err := e.replayProposalStateWithResultsLocked(blk)
		if err != nil {
			log.Printf("[consensus] precommit quorum replay failed: %v", err)
			e.step = prevStep
			return
		}
		stateToCommit = replayed
		resultsToCommit = replayedRes
	}

	blkCopy := *blk
	blkCopy.CommitVotes = BuildCommitVotes(quorumVotes)

	if stateToCommit != nil {
		if err := e.commitWithResultsLocked(&blkCopy, stateToCommit, resultsToCommit); err != nil {
			log.Printf("[consensus] commit failed: %v", err)
			e.step = prevStep
			return
		}
	}

	// Reset per-height consensus state including locks for the new height.
	e.resetRoundStateLocked()
}

// AdvanceRound advances BFT view-change round on timeout and resets step state
// while preserving any Tendermint safety lock from an earlier polka.
func (e *Engine) AdvanceRound() uint32 {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.advanceRoundLocked()
	return e.round
}

// Round returns the current BFT round number.
func (e *Engine) Round() uint32 {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.round
}

func (e *Engine) advanceRoundLocked() {
	e.advanceToRoundLocked(e.round + 1)
}

func (e *Engine) advanceToRoundLocked(targetRound uint32) {
	if targetRound <= e.round {
		return
	}
	e.round = targetRound
	e.step = StepPropose
	e.roundStartedAt = time.Now()
	e.proposal = nil
	e.proposalState = nil
	e.proposalResults = nil
}
