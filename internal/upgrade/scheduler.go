package upgrade

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"

	"github.com/oenexa/oenexa/internal/crypto"
)

var (
	ErrTimelockViolation    = errors.New("governance timelock violation: activation height is within mandatory lock period")
	ErrProposalVetoed       = errors.New("governance proposal has been vetoed by security council")
	ErrUnauthorizedProposer = errors.New("proposer is not an active validator")
	ErrConflictingHeight    = errors.New("validator already voted for a different activation height of this version")
)

// ─────────────────────────────────────────────────────────────────────────────
// On-chain upgrade proposal
// ─────────────────────────────────────────────────────────────────────────────

// Proposal is a signed, gossip-able message that a validator emits to propose
// upgrading all nodes to a specific software version at a specific block height.
type Proposal struct {
	TargetVersion Version
	TargetHeight  uint64
	Proposer      [crypto.AddressSize]byte
	PublicKey     []byte
	Signature     []byte // ML-DSA-65 over payload()
}

// proposalKey identifies a proposal by both version and activation height.
// Votes for different heights must never be pooled together: doing so lets
// nodes schedule different activation heights depending on gossip arrival order.
func proposalKey(p *Proposal) string {
	return fmt.Sprintf("%s@%d", p.TargetVersion.String(), p.TargetHeight)
}

// payload returns the canonical bytes that are signed.
func (p *Proposal) payload() []byte {
	var buf []byte
	buf = append(buf, []byte(p.TargetVersion.String())...)
	b8 := make([]byte, 8)
	binary.BigEndian.PutUint64(b8, p.TargetHeight)
	buf = append(buf, b8...)
	buf = append(buf, p.Proposer[:]...)
	return buf
}

// Sign signs the proposal with the given ML-DSA-65 private key bytes.
func (p *Proposal) Sign(privKeyBytes []byte) error {
	sig, err := crypto.Sign(privKeyBytes, p.payload())
	if err != nil {
		return err
	}
	p.Signature = sig
	return nil
}

// Verify checks the proposal signature.
func (p *Proposal) Verify() (bool, error) {
	if len(p.PublicKey) != crypto.PublicKeySize {
		return false, nil
	}
	addr := crypto.DeriveAddress(p.PublicKey)
	if addr != p.Proposer {
		return false, nil
	}
	return crypto.Verify(p.PublicKey, p.payload(), p.Signature)
}

// ─────────────────────────────────────────────────────────────────────────────
// Scheduler with 48-Hour Governance Timelock & Emergency Veto Protocol
// ─────────────────────────────────────────────────────────────────────────────

// ReadyFunc The Scheduler calls Upgrade ReadyFunc when a pending upgrade should be
// applied.  The caller should shut down gracefully then invoke Apply().
type ReadyFunc func(proposal *Proposal)

// Scheduler watches committed block heights and fires UpgradeReadyFunc when a
// scheduled upgrade height is reached. It also tracks validator quorum,
// enforces minimum timelock delays, and processes emergency vetoes.
type Scheduler struct {
	mu                 sync.Mutex
	proposals          map[string]*Proposal         // version@height → proposal
	votes              map[string]map[string]bool   // version@height → voterAddrHex → bool
	voterHeight        map[string]map[string]uint64 // version → voterAddrHex → chosen height
	scheduled          *Proposal                    // proposal that reached quorum
	quorumHeights      map[string]uint64            // version@height → height when quorum reached
	vetoed             map[string]bool              // version string → true if vetoed
	vetoReasons        map[string]string            // version string → audit rationale
	currentHeight      uint64
	minActivationDelay uint64 // min blocks delay between quorum & target height (e.g. 86400 blocks)
	totalVoters        int
	allowedProposer    func([crypto.AddressSize]byte) bool
	onReady            ReadyFunc
}

// NewScheduler creates a Scheduler.
// totalVoters is the total number of validators in the current epoch.
func NewScheduler(totalVoters int, onReady ReadyFunc) *Scheduler {
	return &Scheduler{
		proposals:     make(map[string]*Proposal),
		votes:         make(map[string]map[string]bool),
		voterHeight:   make(map[string]map[string]uint64),
		quorumHeights: make(map[string]uint64),
		vetoed:        make(map[string]bool),
		vetoReasons:   make(map[string]string),
		totalVoters:   totalVoters,
		onReady:       onReady,
	}
}

// SetMinActivationDelay configures the minimum blocks required between quorum and upgrade activation.
func (s *Scheduler) SetMinActivationDelay(delay uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.minActivationDelay = delay
}

// SetValidatorChecker configures a predicate restricting upgrade proposal votes to active validators.
func (s *Scheduler) SetValidatorChecker(fn func([crypto.AddressSize]byte) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.allowedProposer = fn
}

// Veto applies an emergency freeze/cancellation to an upgrade proposal.
func (s *Scheduler) Veto(versionKey string, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.vetoed[versionKey] = true
	s.vetoReasons[versionKey] = reason
	log.Printf("[upgrade] EMERGENCY VETO APPLIED for proposal %s: %s", versionKey, reason)

	if s.scheduled != nil && s.scheduled.TargetVersion.String() == versionKey {
		s.scheduled = nil
	}
	// Remove proposals and votes for every height of the vetoed version.
	for key := range s.proposals {
		if strings.HasPrefix(key, versionKey+"@") {
			delete(s.proposals, key)
			delete(s.votes, key)
			delete(s.quorumHeights, key)
		}
	}
	delete(s.voterHeight, versionKey)
	return nil
}

// AddProposal records a signed upgrade proposal.
// Returns true if this proposal now has quorum (> 2/3 of validators).
func (s *Scheduler) AddProposal(p *Proposal) (bool, error) {
	if p == nil {
		return false, errors.New("nil upgrade proposal")
	}
	ok, err := p.Verify()
	if err != nil || !ok {
		return false, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.allowedProposer != nil && !s.allowedProposer(p.Proposer) {
		return false, fmt.Errorf("%w: %s", ErrUnauthorizedProposer, crypto.AddressToHex(p.Proposer))
	}

	version := p.TargetVersion.String()
	if s.vetoed[version] {
		return false, fmt.Errorf("%w: %s", ErrProposalVetoed, s.vetoReasons[version])
	}

	voterKey := crypto.ToHex(p.Proposer)
	if prev, voted := s.voterHeight[version][voterKey]; voted && prev != p.TargetHeight {
		return false, fmt.Errorf("%w: %s voted for %d and %d",
			ErrConflictingHeight, voterKey, prev, p.TargetHeight)
	}

	key := proposalKey(p)
	if _, exists := s.proposals[key]; !exists {
		s.proposals[key] = p
		s.votes[key] = make(map[string]bool)
	}
	if s.voterHeight[version] == nil {
		s.voterHeight[version] = make(map[string]uint64)
	}
	s.voterHeight[version][voterKey] = p.TargetHeight
	s.votes[key][voterKey] = true

	quorum := s.hasQuorum(key)
	if !quorum {
		return false, nil
	}

	// Only one upgrade can be pending at a time. If several heights of the
	// same version reach quorum, prefer the earliest activation height so the
	// outcome does not depend on gossip arrival order.
	shouldSchedule := s.scheduled == nil ||
		(s.scheduled.TargetVersion.String() == version && p.TargetHeight < s.scheduled.TargetHeight)
	if shouldSchedule {
		if s.minActivationDelay > 0 && (p.TargetHeight < s.currentHeight || p.TargetHeight-s.currentHeight < s.minActivationDelay) {
			minHeight := uint64(math.MaxUint64)
			if s.currentHeight <= math.MaxUint64-s.minActivationDelay {
				minHeight = s.currentHeight + s.minActivationDelay
			}
			return false, fmt.Errorf("%w: target %d < required %d (current %d + delay %d)",
				ErrTimelockViolation, p.TargetHeight, minHeight, s.currentHeight, s.minActivationDelay)
		}
		s.scheduled = p
		s.quorumHeights[key] = s.currentHeight
		log.Printf("[upgrade] quorum reached for %s at height %d (current %d, delay %d)",
			p.TargetVersion, p.TargetHeight, s.currentHeight, s.minActivationDelay)
	}
	return quorum, nil
}

// hasQuorum returns true if > 2/3 of validators have signed this proposal.
// Must be called with s.mu held.
func (s *Scheduler) hasQuorum(versionKey string) bool {
	count := len(s.votes[versionKey])
	return 3*count > 2*s.totalVoters
}

// OnBlock is called by the node for each committed block height.
// If the scheduled upgrade height is reached, onReady is invoked in a goroutine.
func (s *Scheduler) OnBlock(height uint64) {
	s.mu.Lock()
	s.currentHeight = height
	p := s.scheduled
	s.mu.Unlock()

	if p == nil {
		return
	}
	if height >= p.TargetHeight {
		log.Printf("[upgrade] block %d reached upgrade target %d — triggering %s",
			height, p.TargetHeight, p.TargetVersion)
		if s.onReady != nil {
			go s.onReady(p)
		}
		// Clear to prevent repeated firings.
		s.mu.Lock()
		s.scheduled = nil
		s.mu.Unlock()
	}
}

// Scheduled returns the current pending upgrade proposal or nil.
func (s *Scheduler) Scheduled() *Proposal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scheduled
}
