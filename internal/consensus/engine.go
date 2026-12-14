// Package consensus implements the Byzantine Fault Tolerant (BFT) consensus engine for OENEXA Layer-1.
package consensus

import (
	"context"
	"errors"
	"log"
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
	blockInterval   time.Duration
	roundTimeout    time.Duration
	step            BFTStep
	round           uint32
	roundStartedAt  time.Time
	proposal        *core.Block
	proposalState   *state.DB
	proposalResults []*state.TxResult
	lastOwnProposal *core.Block
	heightProposals map[[crypto.HashSize]byte]*core.Block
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
		heightProposals: make(map[[crypto.HashSize]byte]*core.Block),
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
	e.validatorPriv = nil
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

// ValidatorSet returns the consensus engine's active validator set.
func (e *Engine) ValidatorSet() *ValidatorSet {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.validatorSet
}

// Run starts the block-production loop; it blocks until ctx is canceled.
func (e *Engine) Run(ctx context.Context) {
	ticker := time.NewTicker(e.effectiveBlockInterval())
	defer ticker.Stop()
	e.mu.Lock()
	valAddr := e.validatorAddr
	e.mu.Unlock()
	log.Printf("[consensus] engine started, validator=%s", crypto.ToHex(valAddr))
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

// CommitCh returns a channel that receives every committed block.
func (e *Engine) CommitCh() <-chan *core.Block { return e.commitCh }

// InjectBlock appends a block that was loaded from persistent storage during node startup.
func (e *Engine) InjectBlock(blk *core.Block) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if blk != nil {
		for _, ev := range blk.Evidence {
			k := EvidenceKey(ev)
			e.appliedEvidence[k] = true
			delete(e.pendingEvidence, k)
			if e.validatorSet != nil {
				e.validatorSet.SlashOnce(k, ev.Voter, 1)
			}
		}
	}
	e.appendChainLocked(blk)
	e.resetRoundStateLocked()
}

func (e *Engine) resetRoundStateLocked() {
	e.step = StepPropose
	e.round = 0
	e.roundStartedAt = time.Now()
	e.proposal = nil
	e.proposalState = nil
	e.proposalResults = nil
	e.lastOwnProposal = nil
	e.heightProposals = make(map[[crypto.HashSize]byte]*core.Block)
	e.lockedRound = -1
	e.lockedBlock = nil
	e.validRound = -1
	e.validBlock = nil
	e.prevotes = make(map[uint32]map[[crypto.HashSize]byte]map[string]*Vote)
	e.precommits = make(map[uint32]map[[crypto.HashSize]byte]map[string]*Vote)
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

// Step triggers a single local consensus tick (propose/round advance check).
func (e *Engine) Step(ctx context.Context) error {
	return e.produceBlock(ctx)
}

// ValidatorAddr returns the engine's local validator address.
func (e *Engine) ValidatorAddr() [crypto.AddressSize]byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.validatorAddr
}

// ValidatorCount returns the count of active validators in the validator set.
func (e *Engine) ValidatorCount() int {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	vs := e.validatorSet
	e.mu.Unlock()
	if vs == nil {
		return 0
	}
	return vs.Len()
}
