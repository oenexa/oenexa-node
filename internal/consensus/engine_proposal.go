package consensus

import (
	"errors"
	"fmt"
	"log"
	"math/bits"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

// ProcessProposal validates a block proposal deterministically without mutating persistent storage.
func (e *Engine) ProcessProposal(blk *core.Block) error {
	if err := blk.ValidateBasic(); err != nil {
		return err
	}
	if len(blk.Txs) > MaxTxPerBlock {
		return fmt.Errorf("block tx count %d exceeds max %d", len(blk.Txs), MaxTxPerBlock)
	}
	if len(blk.Evidence) > MaxEvidencePerBlock {
		return fmt.Errorf("block evidence count %d exceeds max %d", len(blk.Evidence), MaxEvidencePerBlock)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	height := e.heightLocked()
	if blk.Header.Height != height {
		return fmt.Errorf("proposal height %d does not match chain height %d", blk.Header.Height, height)
	}

	proposer := e.validatorSet.ProposerForRound(height, e.round)
	blockSigner := proposer
	if proposer == nil || proposer.VotingPower == 0 || blk.Header.ValidatorAddr != proposer.Address {
		other := e.validatorSet.Get(blk.Header.ValidatorAddr)
		if other != nil &&
			other.VotingPower > 0 &&
			len(other.PublicKey) == crypto.PublicKeySize &&
			blk.VerifyValidatorSig(other.PublicKey) == nil {
			// Tendermint liveness: allow re-proposing a polka-backed / locked validBlock
			// originally signed by an active validator even after a view-change round.
			if e.hasPolkaForBlockLocked(blk.Hash) {
				blockSigner = other
			} else {
				return ErrWrongRoundProposer
			}
		} else {
			return errors.New("invalid proposer")
		}
	}

	// Mandatory cryptographic signature verification for EVERY proposer (local or remote).
	if len(blockSigner.PublicKey) != crypto.PublicKeySize {
		return fmt.Errorf("proposer %s missing valid ML-DSA-65 public key", crypto.ToHex(blockSigner.Address))
	}
	if err := blk.VerifyValidatorSig(blockSigner.PublicKey); err != nil {
		return fmt.Errorf("invalid block validator signature: %w", err)
	}

	// Chain linkage validation.
	prev := e.blockByHeightLocked(height - 1)
	if prev == nil {
		return fmt.Errorf("missing parent block at height %d", height-1)
	}
	if blk.Header.PrevHash != prev.Hash {
		return errors.New("invalid parent block hash")
	}
	if blk.Header.Timestamp <= prev.Header.Timestamp {
		return fmt.Errorf("block timestamp %d not after parent timestamp %d", blk.Header.Timestamp, prev.Header.Timestamp)
	}
	if blk.Header.Timestamp > time.Now().Add(MaxFutureBlockDrift).UnixNano() {
		return fmt.Errorf("block timestamp %d exceeds max future drift", blk.Header.Timestamp)
	}

	// Verify all attached equivocation evidence signatures deterministically.
	for _, ev := range blk.Evidence {
		if err := e.verifyEvidenceLocked(ev, height); err != nil {
			return fmt.Errorf("invalid equivocation evidence: %w", err)
		}
	}

	// Transaction validation & Merkle root verification (reject duplicates to neutralize CVE-2012-2459 malleability).
	expectedChainID := e.effectiveChainIDLocked()
	txHashes := make([][crypto.HashSize]byte, len(blk.Txs))
	seenTx := make(map[[crypto.HashSize]byte]bool, len(blk.Txs))
	for i, tx := range blk.Txs {
		if tx == nil {
			return fmt.Errorf("nil transaction at index %d", i)
		}
		if err := tx.ValidateForChain(expectedChainID); err != nil {
			return fmt.Errorf("invalid transaction at index %d (%s): %w", i, crypto.ToHex(tx.Hash), err)
		}
		if seenTx[tx.Hash] {
			return fmt.Errorf("duplicate transaction at index %d (%s)", i, crypto.ToHex(tx.Hash))
		}
		seenTx[tx.Hash] = true
		txHashes[i] = tx.Hash
	}
	expectedMerkle := core.ComputeMerkleRoot(txHashes)
	if expectedMerkle != blk.Header.MerkleRoot {
		return errors.New("invalid transactions merkle root")
	}

	// Speculative dry-run state transition using PreviewRoot (never writes LevelDB!).
	snap := e.state.Snapshot()
	baseFee := prev.Header.BaseFee
	var totalGas, totalBurned, totalTip uint64
	txResults := make([]*state.TxResult, len(blk.Txs))

	for i, tx := range blk.Txs {
		result, err := applyTxFunc(snap, tx, core.BlockGasLimit-totalGas, e.execVM, baseFee)
		if err != nil {
			return fmt.Errorf("transaction execution failed (%s): %w", crypto.ToHex(tx.Hash), err)
		}
		txResults[i] = result
		var c1, c2 uint64
		totalGas, c1 = bits.Add64(totalGas, result.GasUsed, 0)
		totalBurned, c2 = bits.Add64(totalBurned, result.BurnedFee, 0)
		var c3 uint64
		totalTip, c3 = bits.Add64(totalTip, result.ValidatorTip, 0)
		if c1 != 0 || c2 != 0 || c3 != 0 || totalGas > core.BlockGasLimit {
			return errors.New("block gas limit or fee accumulator overflow")
		}
	}

	if totalGas != blk.Header.GasUsed {
		return fmt.Errorf("gas used mismatch: header has %d, computed %d", blk.Header.GasUsed, totalGas)
	}
	if totalBurned != blk.Header.BurnedFees {
		return fmt.Errorf("burned fees mismatch: header has %d, computed %d", blk.Header.BurnedFees, totalBurned)
	}
	expectedBaseFee := core.NextBaseFee(baseFee, totalGas)
	if blk.Header.BaseFee != expectedBaseFee {
		return fmt.Errorf("base fee mismatch: header has %d, expected %d", blk.Header.BaseFee, expectedBaseFee)
	}

	reward := core.BlockReward(height)
	income, carry := bits.Add64(totalTip, reward, 0)
	if carry != 0 {
		return errors.New("validator income overflow")
	}
	if income > 0 {
		valAcc := snap.GetAccount(blk.Header.ValidatorAddr)
		newBal, c2 := bits.Add64(valAcc.Balance, income, 0)
		if c2 != 0 {
			return errors.New("validator balance overflow")
		}
		valAcc.Balance = newBal
		snap.SetAccount(blk.Header.ValidatorAddr, valAcc)
	}

	// Apply deterministic slashing penalties from verified evidence.
	applyEvidenceSlashing(snap, blk.Evidence)

	computedRoot := snap.PreviewRoot()
	if computedRoot != blk.Header.StateRoot {
		return fmt.Errorf("state root mismatch: header has %s, computed %s", crypto.ToHex(blk.Header.StateRoot), crypto.ToHex(computedRoot))
	}

	if e.heightProposals == nil {
		e.heightProposals = make(map[[crypto.HashSize]byte]*core.Block)
	}
	e.heightProposals[blk.Hash] = blk

	if e.step > StepPropose {
		return nil
	}

	// Tendermint locking invariant: do not prevote for a block conflicting with our lock
	// unless a valid polka exists in a strictly newer round; emit a nil prevote instead
	// so the round can advance cleanly.
	if e.lockedBlock != nil && e.lockedBlock.Hash != blk.Hash && !e.hasPolkaSinceLocked(blk.Hash) {
		e.step = StepPrevote
		e.castVoteLocked(VotePrevote, height, crypto.ZeroHash)
		return nil
	}

	e.proposal = blk
	e.proposalState = snap
	e.proposalResults = txResults
	e.step = StepPrevote
	e.castVoteLocked(VotePrevote, height, blk.Hash)
	return nil
}

func (e *Engine) hasPolkaSinceLocked(hash [crypto.HashSize]byte) bool {
	for r, byHash := range e.prevotes {
		if int64(r) <= e.lockedRound {
			continue
		}
		if votes := byHash[hash]; len(votes) > 0 && e.hasVoteQuorumLocked(votes) {
			return true
		}
	}
	return false
}

func (e *Engine) replayProposalStateWithResultsLocked(blk *core.Block) (*state.DB, []*state.TxResult, error) {
	if blk == nil || blk.Header.Height == 0 || blk.Header.Height > e.heightLocked() {
		return nil, nil, errors.New("invalid proposal block for replay")
	}
	prev := e.blockByHeightLocked(blk.Header.Height - 1)
	if prev == nil {
		return nil, nil, fmt.Errorf("missing parent block at height %d", blk.Header.Height-1)
	}
	snap := e.state.Snapshot()
	baseFee := prev.Header.BaseFee
	var totalGas, totalTip uint64
	results := make([]*state.TxResult, len(blk.Txs))
	for i, tx := range blk.Txs {
		result, err := applyTxFunc(snap, tx, core.BlockGasLimit-totalGas, e.execVM, baseFee)
		if err != nil {
			return nil, nil, err
		}
		results[i] = result
		totalGas += result.GasUsed
		totalTip += result.ValidatorTip
		if totalGas > core.BlockGasLimit {
			return nil, nil, errors.New("block gas limit exceeded")
		}
	}
	reward := core.BlockReward(blk.Header.Height)
	income, carry := bits.Add64(totalTip, reward, 0)
	if carry != 0 {
		return nil, nil, errors.New("validator income overflow")
	}
	if income > 0 {
		valAcc := snap.GetAccount(blk.Header.ValidatorAddr)
		newBal, c2 := bits.Add64(valAcc.Balance, income, 0)
		if c2 != 0 {
			return nil, nil, errors.New("validator balance overflow")
		}
		valAcc.Balance = newBal
		snap.SetAccount(blk.Header.ValidatorAddr, valAcc)
	}
	applyEvidenceSlashing(snap, blk.Evidence)
	if snap.PreviewRoot() != blk.Header.StateRoot {
		return nil, nil, errors.New("replayed state root mismatch")
	}
	return snap, results, nil
}

func (e *Engine) buildBlock(height uint64) (*core.Block, *state.DB, error) {
	blk, snap, _, err := e.buildBlockWithResults(height)
	return blk, snap, err
}

// buildBlockWithResults assembles a new block on a read-only state snapshot and returns tx results.
func (e *Engine) buildBlockWithResults(height uint64) (*core.Block, *state.DB, []*state.TxResult, error) {
	prev := e.blockByHeightLocked(height - 1)
	if prev == nil {
		return nil, nil, nil, fmt.Errorf("missing parent block at height %d", height-1)
	}
	prevHash := prev.Hash
	baseFee := prev.Header.BaseFee
	snap := e.state.Snapshot()

	var pending []*core.Transaction
	if e.pool != nil {
		pending = e.pool.PendingForBlock(snap, baseFee, MaxTxPerBlock)
	}
	var included []*core.Transaction
	var includedResults []*state.TxResult
	var totalGas, totalBurned, totalTip uint64

	for _, tx := range pending {
		txSnap := snap.Snapshot()
		result, err := applyTxFunc(snap, tx, core.BlockGasLimit-totalGas, e.execVM, baseFee)
		if err != nil || (result != nil && !result.Success && tx.Type != core.TxCall) {
			snap.Apply(txSnap)
			var rErr error
			if result != nil {
				rErr = result.Error
			}
			log.Printf("[consensus] buildBlock: skipping invalid/reverted tx %x: err=%v, resErr=%v", tx.Hash[:4], err, rErr)
			continue
		}
		var cb1, cb2 uint64
		totalBurned, cb1 = bits.Add64(totalBurned, result.BurnedFee, 0)
		totalTip, cb2 = bits.Add64(totalTip, result.ValidatorTip, 0)
		if cb1 != 0 || cb2 != 0 {
			snap.Apply(txSnap)
			break
		}
		totalGas += result.GasUsed
		included = append(included, tx)
		includedResults = append(includedResults, result)
		if totalGas >= core.BlockGasLimit {
			break
		}
	}

	reward := core.BlockReward(height)
	income, carry := bits.Add64(totalTip, reward, 0)
	if carry != 0 {
		return nil, nil, nil, errors.New("validator income overflow")
	}
	if income > 0 {
		validator := snap.GetAccount(e.validatorAddr)
		newBal, c2 := bits.Add64(validator.Balance, income, 0)
		if c2 != 0 {
			return nil, nil, nil, errors.New("validator balance overflow")
		}
		validator.Balance = newBal
		snap.SetAccount(e.validatorAddr, validator)
	}

	evidence := e.collectEvidenceLocked()
	applyEvidenceSlashing(snap, evidence)

	stateRoot := snap.PreviewRoot()
	nextBaseFee := core.NextBaseFee(baseFee, totalGas)

	blkTS := time.Now().UnixNano()
	if blkTS <= prev.Header.Timestamp {
		blkTS = prev.Header.Timestamp + 1
	}
	blk, err := newBlockFunc(
		height, prevHash, stateRoot,
		blkTS,
		e.validatorAddr, included, totalGas, nextBaseFee, totalBurned,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(evidence) > 0 {
		blk.Evidence = evidence
		blk.Hash = blk.ComputeHash()
	}

	if e.signer != nil {
		if err := e.signer.SignBlock(blk); err != nil {
			return nil, nil, nil, err
		}
	} else {
		if err := blk.SignHeader(e.validatorPriv); err != nil {
			return nil, nil, nil, err
		}
	}
	return blk, snap, includedResults, nil
}

// BuildBlock assembles a new block on a state snapshot. Exported for tests and tooling.
func (e *Engine) BuildBlock(height uint64) (*core.Block, *state.DB, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.buildBlock(height)
}

// BuildBlockWithResults assembles a block on a state snapshot and returns execution receipts/results.
func (e *Engine) BuildBlockWithResults(height uint64) (*core.Block, *state.DB, []*state.TxResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.buildBlockWithResults(height)
}
