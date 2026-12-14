package consensus

import (
	"errors"
	"math/bits"
	"sync"

	"github.com/oenexa/oenexa/internal/crypto"
)

// Validator represents a single consensus participant.
type Validator struct {
	Address     [crypto.AddressSize]byte
	PublicKey   []byte // ML-DSA-65 public key
	VotingPower uint64
}

// ValidatorSet is a thread-safe validator set for a given epoch.
type ValidatorSet struct {
	mu             sync.RWMutex
	validators     []*Validator
	totalPower     uint64
	addressIndex   map[string]int
	basePowers     map[string]uint64
	slashedCounts  map[string]uint64
	appliedSlashes map[string]bool
}

// NewValidatorSet creates a ValidatorSet from a slice of Validators.
func NewValidatorSet(validators []*Validator) (*ValidatorSet, error) {
	if len(validators) == 0 {
		return nil, errors.New("validator set must not be empty")
	}
	var total uint64
	idx := make(map[string]int, len(validators))
	basePowers := make(map[string]uint64, len(validators))
	for i, v := range validators {
		if v == nil {
			return nil, errors.New("nil validator in validator set")
		}
		key := crypto.ToHex(v.Address)
		if _, dup := idx[key]; dup {
			return nil, errors.New("duplicate validator address")
		}
		idx[key] = i
		basePowers[key] = v.VotingPower
		var carry uint64
		total, carry = bits.Add64(total, v.VotingPower, 0)
		if carry != 0 {
			return nil, errors.New("validator total voting power overflow")
		}
	}
	return &ValidatorSet{
		validators:     validators,
		totalPower:     total,
		addressIndex:   idx,
		basePowers:     basePowers,
		slashedCounts:  make(map[string]uint64),
		appliedSlashes: make(map[string]bool),
	}, nil
}

func (vs *ValidatorSet) sumUniquePowerLocked(addresses [][crypto.AddressSize]byte) uint64 {
	var power uint64
	seen := make(map[string]bool, len(addresses))
	for _, addr := range addresses {
		key := crypto.ToHex(addr)
		if seen[key] {
			continue
		}
		seen[key] = true
		if i, ok := vs.addressIndex[key]; ok {
			power += vs.validators[i].VotingPower
		}
	}
	return power
}

// HasQuorum returns true if the given set of addresses holds > 2/3 of total power.
func (vs *ValidatorSet) HasQuorum(addresses [][crypto.AddressSize]byte) bool {
	if vs == nil {
		return false
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()
	power := vs.sumUniquePowerLocked(addresses)
	// Check 3*power > 2*totalPower in 128-bit arithmetic to prevent uint64 overflow.
	hiL, loL := bits.Mul64(3, power)
	hiR, loR := bits.Mul64(2, vs.totalPower)
	return hiL > hiR || (hiL == hiR && loL > loR)
}

// HasOneThirdPlusPower returns true if the given set of addresses holds strictly > 1/3
// of total voting power (exceeding the BFT Byzantine fault tolerance threshold f).
func (vs *ValidatorSet) HasOneThirdPlusPower(addresses [][crypto.AddressSize]byte) bool {
	if vs == nil {
		return false
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()
	power := vs.sumUniquePowerLocked(addresses)
	hiL, loL := bits.Mul64(3, power)
	return hiL > 0 || loL > vs.totalPower
}

// Proposer returns the validator responsible for proposing at the given height
// using round-robin selection.
func (vs *ValidatorSet) Proposer(height uint64) *Validator {
	return vs.ProposerForRound(height, 0)
}

// ProposerForRound returns the validator responsible for proposing at height+round,
// skipping jailed/zero-power validators whenever active power remains.
func (vs *ValidatorSet) ProposerForRound(height uint64, round uint32) *Validator {
	if vs == nil {
		return nil
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()
	n := uint64(len(vs.validators))
	if n == 0 {
		return nil
	}
	start := (height + uint64(round)) % n
	for off := uint64(0); off < n; off++ {
		cand := vs.validators[(start+off)%n]
		if cand.VotingPower > 0 {
			return cand
		}
	}
	return vs.validators[start]
}

// Get returns the validator with the given address or nil.
func (vs *ValidatorSet) Get(addr [crypto.AddressSize]byte) *Validator {
	if vs == nil {
		return nil
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()
	key := crypto.ToHex(addr)
	if i, ok := vs.addressIndex[key]; ok {
		return vs.validators[i]
	}
	return nil
}

// Contains returns true if the address belongs to the validator set.
func (vs *ValidatorSet) Contains(addr [crypto.AddressSize]byte) bool {
	return vs.Get(addr) != nil
}

// Len returns the active number of validators in the set.
func (vs *ValidatorSet) Len() int {
	if vs == nil {
		return 0
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()
	return len(vs.validators)
}

// All returns all validators.
func (vs *ValidatorSet) All() []*Validator {
	if vs == nil {
		return nil
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()
	out := make([]*Validator, len(vs.validators))
	copy(out, vs.validators)
	return out
}

// TotalPower returns the aggregate voting power.
func (vs *ValidatorSet) TotalPower() uint64 {
	if vs == nil {
		return 0
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()
	return vs.totalPower
}

// Slash reduces a validator's voting power by penalty.
// Returns true if the validator was found and slashed.
func (vs *ValidatorSet) Slash(addr [crypto.AddressSize]byte, penalty uint64) bool {
	return vs.SlashOnce("", addr, penalty)
}

// SlashOnce idempotently slashes a validator for a given evidenceKey (when non-empty).
// Duplicate calls with the same evidenceKey return false without double-slashing.
func (vs *ValidatorSet) SlashOnce(evidenceKey string, addr [crypto.AddressSize]byte, penalty uint64) bool {
	if vs == nil {
		return false
	}
	vs.mu.Lock()
	defer vs.mu.Unlock()
	if evidenceKey != "" && vs.appliedSlashes[evidenceKey] {
		return false
	}
	key := crypto.ToHex(addr)
	idx, ok := vs.addressIndex[key]
	if !ok {
		return false
	}
	if vs.appliedSlashes == nil {
		vs.appliedSlashes = make(map[string]bool)
	}
	if vs.slashedCounts == nil {
		vs.slashedCounts = make(map[string]uint64)
	}
	if evidenceKey != "" {
		vs.appliedSlashes[evidenceKey] = true
	}
	vs.slashedCounts[key] = addSaturating64(vs.slashedCounts[key], penalty)
	val := vs.validators[idx]
	if penalty > val.VotingPower {
		penalty = val.VotingPower
	}
	val.VotingPower -= penalty
	vs.totalPower -= penalty
	return true
}
