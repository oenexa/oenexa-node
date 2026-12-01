// Package consensus implements the Byzantine Fault Tolerant (BFT) consensus engine for OENEXA Layer-1.
package consensus

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/bits"
	"sort"
	"sync"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/upgrade"
	"github.com/oenexa/oenexa/internal/vm"
)

// ErrWrongRoundProposer indicates a block was cryptographically signed by an
// active validator, but that validator is not the proposer for this node's
// local BFT round (for example during a round change or catch-up).
var ErrWrongRoundProposer = errors.New("proposal from valid validator for non-local consensus round")

const (
	BlockInterval           = 2 * time.Second
	RoundTimeout            = 4 * time.Second
	MaxFutureBlockDrift     = 15 * time.Second
	MaxTxPerBlock           = 10_000
	MaxEvidencePerBlock     = 64
	MaxInMemoryChainBlocks  = 1024
	RetainedChainTailBlocks = 256
)

type BFTStep int

const (
	StepPropose BFTStep = iota
	StepPrevote
	StepPrecommit
	StepCommit
)

// Engine drives BFT block production and validation.
type Engine struct {
	mu sync.Mutex

	validatorAddr [crypto.AddressSize]byte
	validatorPub  []byte
	validatorPriv []byte
	signer        ValidatorSigner

	validatorSet *ValidatorSet
	state        *state.DB
	pool         *mempool.Mempool
	execVM       *vm.VM
	upgradeMgr   *upgrade.Manager
	chainID      uint64

	chainBase       uint64
	chain           []*core.Block
	commitCh        chan *core.Block
	blockByHeightFn func(uint64) (*core.Block, error)
	blockByHashFn   func([crypto.HashSize]byte) (*core.Block, error)

	// BFT round and locking state
	step            BFTStep
	round           uint32
	roundStartedAt  time.Time
	proposal        *core.Block
	proposalState   *state.DB
	proposalResults []*state.TxResult
	lockedRound     int64
	lockedBlock     *core.Block
	validRound      int64
	validBlock      *core.Block

	// Round-scoped BFT vote stores: round -> blockHash -> voterHex -> Vote
	prevotes   map[uint32]map[[crypto.HashSize]byte]map[string]*Vote
	precommits map[uint32]map[[crypto.HashSize]byte]map[string]*Vote

	// Equivocation evidence collected deterministically for inclusion in committed blocks
	pendingEvidence map[string]core.EquivocationEvidence
	appliedEvidence map[string]bool

	// P2P & Persistence Hooks
	OnVoteBroadcast  func(*Vote)
	OnBlockBroadcast func(*core.Block)
	OnBlockCommitted func(blk *core.Block, results []*state.TxResult) error
}

func newEngineBase(
	addr [crypto.AddressSize]byte,
	pub, priv []byte,
	signer ValidatorSigner,
	vs *ValidatorSet,
	st *state.DB,
	pool *mempool.Mempool,
	genesis *core.Block,
	execVM *vm.VM,
	upgradeMgr *upgrade.Manager,
) *Engine {
	return &Engine{
		validatorAddr:   addr,
		validatorPub:    pub,
		validatorPriv:   priv,
		signer:          signer,
		validatorSet:    vs,
		state:           st,
		pool:            pool,
		execVM:          execVM,
		upgradeMgr:      upgradeMgr,
		chainID:         core.ChainID,
		chain:           []*core.Block{genesis},
		commitCh:        make(chan *core.Block, 64),
		lockedRound:     -1,
		validRound:      -1,
		prevotes:        make(map[uint32]map[[crypto.HashSize]byte]map[string]*Vote),
		precommits:      make(map[uint32]map[[crypto.HashSize]byte]map[string]*Vote),
		pendingEvidence: make(map[string]core.EquivocationEvidence),
		appliedEvidence: make(map[string]bool),
	}
}

// NewEngine creates a consensus engine with an in-memory LocalSigner.
// execVM and upgradeMgr may be nil if those features are not needed.
func NewEngine(
	addr [crypto.AddressSize]byte,
	pubKey, privKey []byte,
	vs *ValidatorSet,
	st *state.DB,
	pool *mempool.Mempool,
	genesis *core.Block,
	execVM *vm.VM,
	upgradeMgr *upgrade.Manager,
) *Engine {
	signer := NewLocalSigner(addr, pubKey, privKey)
	return newEngineBase(addr, pubKey, privKey, signer, vs, st, pool, genesis, execVM, upgradeMgr)
}

// NewEngineWithSigner creates a consensus engine using a custom ValidatorSigner (e.g. PersistentLocalSigner, KMS/HSM).
func NewEngineWithSigner(
	signer ValidatorSigner,
	vs *ValidatorSet,
	st *state.DB,
	pool *mempool.Mempool,
	genesis *core.Block,
	execVM *vm.VM,
	upgradeMgr *upgrade.Manager,
) *Engine {
	return newEngineBase(signer.Address(), signer.PublicKey(), nil, signer, vs, st, pool, genesis, execVM, upgradeMgr)
}

// SetSigner updates the active validator signer interface.
func (e *Engine) SetSigner(s ValidatorSigner) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.signer = s
	if s != nil {
		e.validatorAddr = s.Address()
		e.validatorPub = s.PublicKey()
	}
}

// SetBlockLoaders attaches persistent storage lookup callbacks so Engine can prune
// older blocks from RAM while continuing to serve historical height/hash queries.
func (e *Engine) SetBlockLoaders(byHeight func(uint64) (*core.Block, error), byHash func([crypto.HashSize]byte) (*core.Block, error)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.blockByHeightFn = byHeight
	e.blockByHashFn = byHash
}

// SetChainID configures the expected network ChainID enforced on block transactions.
func (e *Engine) SetChainID(chainID uint64) {
	if e == nil || chainID == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.chainID = chainID
}

func (e *Engine) effectiveChainIDLocked() uint64 {
	if e.chainID == 0 {
		return core.ChainID
	}
	return e.chainID
}

func (e *Engine) heightLocked() uint64 {
	return e.chainBase + uint64(len(e.chain))
}

func (e *Engine) blockByHeightLocked(h uint64) *core.Block {
	if h >= e.chainBase {
		idx := h - e.chainBase
		if idx < uint64(len(e.chain)) {
			if b := e.chain[idx]; b != nil {
				return b
			}
		}
	}
	if e.blockByHeightFn != nil {
		if b, err := e.blockByHeightFn(h); err == nil && b != nil {
			return b
		}
	}
	return nil
}

func (e *Engine) appendChainLocked(blk *core.Block) {
	if blk == nil {
		return
	}
	expected := e.heightLocked()
	if blk.Header.Height == expected {
		e.chain = append(e.chain, blk)
	} else if blk.Header.Height > expected {
		for e.heightLocked() <= blk.Header.Height {
			e.chain = append(e.chain, nil)
		}
		e.chain[blk.Header.Height-e.chainBase] = blk
	} else if blk.Header.Height >= e.chainBase {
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

// Signer returns the active validator signer.
func (e *Engine) Signer() ValidatorSigner {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.signer
}

var (
	blockInterval = BlockInterval
	applyTxFunc   = state.ApplyTransaction
	newBlockFunc  = core.NewBlock
)

// Run starts the block-production loop; it blocks until ctx is canceled.
func (e *Engine) Run(ctx context.Context) {
	ticker := time.NewTicker(blockInterval)
	defer ticker.Stop()
	log.Printf("[consensus] engine started, validator=%s", crypto.ToHex(e.validatorAddr))
	for {
		select {
		case <-ctx.Done():
			log.Println("[consensus] engine stopped")
			return
		case <-ticker.C:
			if err := e.produceBlock(ctx); err != nil {
				log.Printf("[consensus] block production error: %v", err)
			}
		}
	}
}

func (e *Engine) produceBlock(_ context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.roundStartedAt.IsZero() {
		e.roundStartedAt = time.Now()
	} else if time.Since(e.roundStartedAt) >= RoundTimeout && e.step != StepCommit {
		e.advanceRoundLocked()
	}

	height := e.heightLocked()
	proposer := e.validatorSet.ProposerForRound(height, e.round)
	if proposer == nil || proposer.Address != e.validatorAddr {
		return nil
	}
	if e.step != StepPropose {
		return nil
	}

	blk, newState, txRes, err := e.buildBlockWithResults(height)
	if err != nil {
		return fmt.Errorf("buildBlock: %w", err)
	}

	e.proposal = blk
	e.proposalState = newState
	e.proposalResults = txRes
	e.step = StepPrevote

	log.Printf("[consensus] Proposing block %d (%x)", height, blk.Hash[:4])
	if e.OnBlockBroadcast != nil {
		e.OnBlockBroadcast(blk)
	}
	e.castVoteLocked(VotePrevote, height, blk.Hash)
	return nil
}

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
	if proposer == nil || blk.Header.ValidatorAddr != proposer.Address {
		if other := e.validatorSet.Get(blk.Header.ValidatorAddr); other != nil &&
			len(other.PublicKey) == crypto.PublicKeySize &&
			blk.VerifyValidatorSig(other.PublicKey) == nil {
			return ErrWrongRoundProposer
		}
		return fmt.Errorf("invalid proposer")
	}

	// Mandatory cryptographic signature verification for EVERY proposer (local or remote).
	if len(proposer.PublicKey) != crypto.PublicKeySize {
		return fmt.Errorf("proposer %s missing valid ML-DSA-65 public key", crypto.ToHex(proposer.Address))
	}
	if err := blk.VerifyValidatorSig(proposer.PublicKey); err != nil {
		return fmt.Errorf("invalid block validator signature: %w", err)
	}

	// Chain linkage validation.
	prev := e.blockByHeightLocked(height - 1)
	if prev == nil {
		return fmt.Errorf("missing parent block at height %d", height-1)
	}
	if blk.Header.PrevHash != prev.Hash {
		return fmt.Errorf("invalid parent block hash")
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

	// Transaction validation & Merkle root verification.
	expectedChainID := e.effectiveChainIDLocked()
	txHashes := make([][crypto.HashSize]byte, len(blk.Txs))
	for i, tx := range blk.Txs {
		if tx == nil {
			return fmt.Errorf("nil transaction at index %d", i)
		}
		if err := tx.ValidateForChain(expectedChainID); err != nil {
			return fmt.Errorf("invalid transaction at index %d (%s): %w", i, crypto.ToHex(tx.Hash), err)
		}
		txHashes[i] = tx.Hash
	}
	expectedMerkle := core.ComputeMerkleRoot(txHashes)
	if expectedMerkle != blk.Header.MerkleRoot {
		return fmt.Errorf("invalid transactions merkle root")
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
		totalGas += result.GasUsed
		totalBurned += result.BurnedFee
		totalTip += result.ValidatorTip
		if totalGas > core.BlockGasLimit {
			return fmt.Errorf("block gas limit exceeded")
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
		return fmt.Errorf("validator income overflow")
	}
	if income > 0 {
		valAcc := snap.GetAccount(proposer.Address)
		newBal, c2 := bits.Add64(valAcc.Balance, income, 0)
		if c2 != 0 {
			return fmt.Errorf("validator balance overflow")
		}
		valAcc.Balance = newBal
		snap.SetAccount(proposer.Address, valAcc)
	}

	// Apply deterministic slashing penalties from verified evidence.
	applyEvidenceSlashing(snap, blk.Evidence)

	computedRoot := snap.PreviewRoot()
	if computedRoot != blk.Header.StateRoot {
		return fmt.Errorf("state root mismatch: header has %s, computed %s", crypto.ToHex(blk.Header.StateRoot), crypto.ToHex(computedRoot))
	}

	if e.step > StepPropose {
		return nil
	}

	// Tendermint locking invariant: do not prevote for a block conflicting with our lock
	// unless a valid polka exists in a strictly newer round.
	if e.lockedBlock != nil && e.lockedBlock.Hash != blk.Hash && !e.hasPolkaSinceLocked(blk.Hash) {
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

// ProcessVote validates and tallies a BFT vote within its explicit round.
func (e *Engine) ProcessVote(v *Vote) error {
	if err := v.Verify(); err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	height := e.heightLocked()
	if v.Height != height {
		return nil
	}
	if !e.validatorSet.Contains(v.Voter) {
		return fmt.Errorf("vote from non-validator")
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
				key := evidenceKey(ev)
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
		e.checkPrevoteQuorumLocked(height, v.Round, hash)
	case VotePrecommit:
		e.checkPrecommitQuorumLocked(height, v.Round, hash)
	}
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

func evidenceKey(ev core.EquivocationEvidence) string {
	return fmt.Sprintf("%s:%d:%d:%d", crypto.ToHex(ev.Voter), ev.Height, ev.Round, ev.VoteType)
}

func (e *Engine) verifyEvidenceLocked(ev core.EquivocationEvidence, currentHeight uint64) error {
	if ev.HashA == ev.HashB {
		return fmt.Errorf("equivocation hashes are identical")
	}
	if ev.Height == 0 || ev.Height > currentHeight {
		return fmt.Errorf("invalid evidence height %d", ev.Height)
	}
	if !e.validatorSet.Contains(ev.Voter) {
		return fmt.Errorf("evidence voter not in validator set")
	}
	if e.appliedEvidence[evidenceKey(ev)] {
		return fmt.Errorf("duplicate equivocation evidence already applied")
	}
	vA := &Vote{
		Type:      ev.VoteType,
		Height:    ev.Height,
		Round:     ev.Round,
		BlockHash: ev.HashA,
		Voter:     ev.Voter,
		PublicKey: ev.PublicKey,
		Signature: ev.SigA,
	}
	vB := &Vote{
		Type:      ev.VoteType,
		Height:    ev.Height,
		Round:     ev.Round,
		BlockHash: ev.HashB,
		Voter:     ev.Voter,
		PublicKey: ev.PublicKey,
		Signature: ev.SigB,
	}
	if err := vA.Verify(); err != nil {
		return fmt.Errorf("invalid evidence vote A: %w", err)
	}
	if err := vB.Verify(); err != nil {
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

func (e *Engine) castVoteLocked(voteType uint8, height uint64, hash [crypto.HashSize]byte) {
	// Non-validator observer full nodes must never sign or broadcast BFT votes.
	if e.validatorSet != nil && !e.validatorSet.Contains(e.validatorAddr) {
		return
	}
	v := &Vote{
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
	if e.proposal != nil && e.proposal.Hash == hash && int64(round) > e.validRound {
		e.validRound = int64(round)
		e.validBlock = e.proposal
	}
	if round != e.round || e.step >= StepPrecommit {
		return
	}
	if e.proposal != nil && e.proposal.Hash == hash {
		e.lockedRound = int64(round)
		e.lockedBlock = e.proposal
	}
	e.step = StepPrecommit
	e.castVoteLocked(VotePrecommit, height, hash)
}

func (e *Engine) checkPrecommitQuorumLocked(height uint64, round uint32, hash [crypto.HashSize]byte) {
	if e.step >= StepCommit {
		return
	}
	roundMap := e.precommits[round]
	if roundMap == nil {
		return
	}
	if !e.hasVoteQuorumLocked(roundMap[hash]) {
		return
	}
	if e.proposal == nil || e.proposal.Hash != hash {
		return
	}

	e.step = StepCommit
	log.Printf("[consensus] Quorum reached for block %d. Committing.", height)

	stateToCommit := e.proposalState
	resultsToCommit := e.proposalResults
	if stateToCommit == nil {
		replayed, replayedRes, err := e.replayProposalStateWithResultsLocked(e.proposal)
		if err != nil {
			log.Printf("[consensus] precommit quorum replay failed: %v", err)
			return
		}
		stateToCommit = replayed
		resultsToCommit = replayedRes
	}

	if stateToCommit != nil {
		if err := e.commitWithResultsLocked(e.proposal, stateToCommit, resultsToCommit); err != nil {
			log.Printf("[consensus] commit failed: %v", err)
		}
	}

	// Reset per-height consensus state including locks for the new height.
	e.step = StepPropose
	e.round = 0
	e.roundStartedAt = time.Now()
	e.proposal = nil
	e.proposalState = nil
	e.proposalResults = nil
	e.lockedRound = -1
	e.lockedBlock = nil
	e.validRound = -1
	e.validBlock = nil
	e.prevotes = make(map[uint32]map[[crypto.HashSize]byte]map[string]*Vote)
	e.precommits = make(map[uint32]map[[crypto.HashSize]byte]map[string]*Vote)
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
	e.round++
	e.step = StepPropose
	e.roundStartedAt = time.Now()
	e.proposal = nil
	e.proposalState = nil
	e.proposalResults = nil
}

func (e *Engine) replayProposalStateWithResultsLocked(blk *core.Block) (*state.DB, []*state.TxResult, error) {
	if blk == nil || blk.Header.Height == 0 || blk.Header.Height > e.heightLocked() {
		return nil, nil, fmt.Errorf("invalid proposal block for replay")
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
			return nil, nil, fmt.Errorf("block gas limit exceeded")
		}
	}
	reward := core.BlockReward(blk.Header.Height)
	income, carry := bits.Add64(totalTip, reward, 0)
	if carry != 0 {
		return nil, nil, fmt.Errorf("validator income overflow")
	}
	if income > 0 {
		valAcc := snap.GetAccount(blk.Header.ValidatorAddr)
		newBal, c2 := bits.Add64(valAcc.Balance, income, 0)
		if c2 != 0 {
			return nil, nil, fmt.Errorf("validator balance overflow")
		}
		valAcc.Balance = newBal
		snap.SetAccount(blk.Header.ValidatorAddr, valAcc)
	}
	applyEvidenceSlashing(snap, blk.Evidence)
	if snap.PreviewRoot() != blk.Header.StateRoot {
		return nil, nil, fmt.Errorf("replayed state root mismatch")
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
		totalGas += result.GasUsed
		totalBurned += result.BurnedFee
		totalTip += result.ValidatorTip
		included = append(included, tx)
		includedResults = append(includedResults, result)
		if totalGas >= core.BlockGasLimit {
			break
		}
	}

	reward := core.BlockReward(height)
	income, carry := bits.Add64(totalTip, reward, 0)
	if carry != 0 {
		return nil, nil, nil, fmt.Errorf("validator income overflow")
	}
	if income > 0 {
		validator := snap.GetAccount(e.validatorAddr)
		newBal, c2 := bits.Add64(validator.Balance, income, 0)
		if c2 != 0 {
			return nil, nil, nil, fmt.Errorf("validator balance overflow")
		}
		validator.Balance = newBal
		snap.SetAccount(e.validatorAddr, validator)
	}

	evidence := e.collectEvidenceLocked()
	applyEvidenceSlashing(snap, evidence)

	stateRoot := snap.PreviewRoot()
	nextBaseFee := core.NextBaseFee(baseFee, totalGas)

	blk, err := newBlockFunc(
		height, prevHash, stateRoot,
		time.Now().UnixNano(),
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

func (e *Engine) commit(blk *core.Block, snap *state.DB) error {
	return e.commitWithResultsLocked(blk, snap, nil)
}

func (e *Engine) commitWithResultsLocked(blk *core.Block, snap *state.DB, results []*state.TxResult) error {
	e.state.Apply(snap)

	for _, ev := range blk.Evidence {
		k := evidenceKey(ev)
		if !e.appliedEvidence[k] {
			e.validatorSet.Slash(ev.Voter, 1)
			e.appliedEvidence[k] = true
			delete(e.pendingEvidence, k)
		}
	}

	if e.OnBlockCommitted != nil {
		if err := e.OnBlockCommitted(blk, results); err != nil {
			return err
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

// CommitCh returns a channel that receives every committed block.
func (e *Engine) CommitCh() <-chan *core.Block { return e.commitCh }

// InjectBlock appends a block that was loaded from persistent storage during node startup.
func (e *Engine) InjectBlock(blk *core.Block) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.appendChainLocked(blk)
}

// BlockByHeight returns the block at the given height or nil.
func (e *Engine) BlockByHeight(h uint64) *core.Block {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.blockByHeightLocked(h)
}

// BlockByHash returns the block with the matching hash or nil.
func (e *Engine) BlockByHash(hash [crypto.HashSize]byte) *core.Block {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, blk := range e.chain {
		if blk != nil && blk.Hash == hash {
			return blk
		}
	}
	if e.blockByHashFn != nil {
		if blk, err := e.blockByHashFn(hash); err == nil && blk != nil {
			return blk
		}
	}
	return nil
}

// Height returns the current chain height (number of blocks including genesis).
func (e *Engine) Height() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.heightLocked()
}

// AcceptVote processes an incoming vote received from a peer validator.
func (e *Engine) AcceptVote(v *Vote) error {
	return e.ProcessVote(v)
}

// ValidatorAddr returns the engine's local validator address.
func (e *Engine) ValidatorAddr() [crypto.AddressSize]byte {
	return e.validatorAddr
}

// ValidatorCount returns the count of active validators in the validator set.
func (e *Engine) ValidatorCount() int {
	if e == nil || e.validatorSet == nil {
		return 0
	}
	return len(e.validatorSet.validators)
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
