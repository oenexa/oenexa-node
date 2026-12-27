package consensus

import (
	"bytes"
	"errors"
	"fmt"
	"sort"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// BuildCommitVotes converts a verified precommit vote map into a deterministic,
// voter-sorted CommitVote slice for attachment to a committed block.
func BuildCommitVotes(votes map[string]*Vote) []core.CommitVote {
	if len(votes) == 0 {
		return nil
	}
	out := make([]core.CommitVote, 0, len(votes))
	for _, v := range votes {
		if v == nil || v.Type != VotePrecommit || v.BlockHash == crypto.ZeroHash {
			continue
		}
		out = append(out, core.CommitVote{
			Height:    v.Height,
			Round:     v.Round,
			Voter:     v.Voter,
			PublicKey: append([]byte(nil), v.PublicKey...),
			Signature: append([]byte(nil), v.Signature...),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return bytes.Compare(out[i].Voter[:], out[j].Voter[:]) < 0
	})
	return out
}

// VerifyCommitCertificate verifies that blk.CommitVotes contains >2/3 active
// validator voting power of valid ML-DSA-65 precommit signatures for blk.Hash
// at blk.Header.Height and chainID (all within a consistent commit round).
func VerifyCommitCertificate(vs *ValidatorSet, blk *core.Block, chainID uint64) error {
	if vs == nil {
		return errors.New("commit cert: nil validator set")
	}
	if blk == nil {
		return errors.New("commit cert: nil block")
	}
	if len(blk.CommitVotes) == 0 {
		return fmt.Errorf("commit cert: block %d has no precommit certificate", blk.Header.Height)
	}
	if chainID == 0 {
		chainID = core.ChainID
	}

	commitRound := blk.CommitVotes[0].Round
	seen := make(map[[crypto.AddressSize]byte]bool, len(blk.CommitVotes))
	voters := make([][crypto.AddressSize]byte, 0, len(blk.CommitVotes))

	for i, cv := range blk.CommitVotes {
		if cv.Height != blk.Header.Height {
			return fmt.Errorf("commit cert[%d]: height %d != block height %d", i, cv.Height, blk.Header.Height)
		}
		if cv.Round != commitRound {
			return fmt.Errorf("commit cert[%d]: mixed commit rounds %d != %d", i, cv.Round, commitRound)
		}
		if seen[cv.Voter] {
			return fmt.Errorf("commit cert[%d]: duplicate voter %x", i, cv.Voter[:4])
		}
		val := vs.Get(cv.Voter)
		if val == nil || val.VotingPower == 0 {
			return fmt.Errorf("commit cert[%d]: voter %x not active validator", i, cv.Voter[:4])
		}
		if !bytes.Equal(val.PublicKey, cv.PublicKey) {
			return fmt.Errorf("commit cert[%d]: voter %x public key mismatch", i, cv.Voter[:4])
		}
		v := &Vote{
			ChainID:   chainID,
			Type:      VotePrecommit,
			Height:    cv.Height,
			Round:     cv.Round,
			BlockHash: blk.Hash,
			Voter:     cv.Voter,
			PublicKey: cv.PublicKey,
			Signature: cv.Signature,
		}
		if err := v.VerifyForChain(chainID); err != nil {
			return fmt.Errorf("commit cert[%d]: %w", i, err)
		}
		seen[cv.Voter] = true
		voters = append(voters, cv.Voter)
	}

	if !vs.HasQuorum(voters) {
		return fmt.Errorf("commit cert: block %d precommits do not reach >2/3 quorum", blk.Header.Height)
	}
	return nil
}

// hasPolkaForBlockLocked reports whether a >2/3 prevote quorum exists for hash in any round,
// or if the engine already holds a Tendermint lock/validBlock on hash.
func (e *Engine) hasPolkaForBlockLocked(hash [crypto.HashSize]byte) bool {
	if hash == crypto.ZeroHash {
		return false
	}
	if e.lockedBlock != nil && e.lockedBlock.Hash == hash {
		return true
	}
	if e.validBlock != nil && e.validBlock.Hash == hash {
		return true
	}
	for _, byHash := range e.prevotes {
		if votes := byHash[hash]; len(votes) > 0 && e.hasVoteQuorumLocked(votes) {
			return true
		}
	}
	return false
}

func (e *Engine) appendChainLocked(blk *core.Block) {
	if blk == nil {
		return
	}
	expected := e.heightLocked()
	switch {
	case blk.Header.Height == expected:
		e.chain = append(e.chain, blk)
	case blk.Header.Height > expected:
		if e.blockByHeightFn != nil && blk.Header.Height >= e.chainBase+MaxInMemoryChainBlocks {
			e.chainBase = blk.Header.Height
			e.chain = []*core.Block{blk}
			return
		}
		for e.heightLocked() <= blk.Header.Height {
			e.chain = append(e.chain, nil)
		}
		e.chain[blk.Header.Height-e.chainBase] = blk
	case blk.Header.Height >= e.chainBase:
		e.chain[blk.Header.Height-e.chainBase] = blk
	}

	if e.blockByHeightFn != nil && len(e.chain) > MaxInMemoryChainBlocks {
		trim := len(e.chain) - RetainedChainTailBlocks
		e.chainBase += uint64(trim) // #nosec G115 -- trim > 0
		tail := make([]*core.Block, RetainedChainTailBlocks)
		copy(tail, e.chain[trim:])
		e.chain = tail
	}
}
