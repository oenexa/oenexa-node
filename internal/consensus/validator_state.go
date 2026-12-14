package consensus

import (
	"encoding/json"
	"errors"
	"math/bits"
	"sort"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	// DefaultEpochBlocks defines how many blocks separate stake-weighted validator power rebalances.
	DefaultEpochBlocks uint64 = 100
	// DefaultStakePerVote converts bonded ONXC pool totals into additional BFT voting power units.
	DefaultStakePerVote uint64 = 1000 * core.OneONXC
)

// ValidatorSetState captures serializable validator power and slash history for restart persistence.
type ValidatorSetState struct {
	Powers         map[string]uint64 `json:"powers"`
	SlashedCounts  map[string]uint64 `json:"slashed_counts"`
	AppliedSlashes []string          `json:"applied_slashes,omitempty"`
}

// ConsensusSnapshot bundles ValidatorSet and DelegationManager state for atomic LevelDB storage.
type ConsensusSnapshot struct {
	ValidatorSet ValidatorSetState `json:"validator_set"`
	Delegation   DelegationState   `json:"delegation"`
}

// SlashCount returns the cumulative slash penalty recorded for addr.
func (vs *ValidatorSet) SlashCount(addr [crypto.AddressSize]byte) uint64 {
	if vs == nil {
		return 0
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()
	return vs.slashedCounts[crypto.ToHex(addr)]
}

// ExportState returns a consistent JSON-serializable snapshot of voting powers and slashes.
func (vs *ValidatorSet) ExportState() ValidatorSetState {
	if vs == nil {
		return ValidatorSetState{}
	}
	vs.mu.RLock()
	defer vs.mu.RUnlock()

	powers := make(map[string]uint64, len(vs.validators))
	for _, v := range vs.validators {
		powers[crypto.ToHex(v.Address)] = v.VotingPower
	}
	slashes := make(map[string]uint64, len(vs.slashedCounts))
	for k, c := range vs.slashedCounts {
		slashes[k] = c
	}
	applied := make([]string, 0, len(vs.appliedSlashes))
	for k := range vs.appliedSlashes {
		applied = append(applied, k)
	}
	sort.Strings(applied)
	return ValidatorSetState{
		Powers:         powers,
		SlashedCounts:  slashes,
		AppliedSlashes: applied,
	}
}

// RestoreState applies persisted voting powers and slash history to matching validators.
func (vs *ValidatorSet) RestoreState(st ValidatorSetState) error {
	if vs == nil {
		return nil
	}
	vs.mu.Lock()
	defer vs.mu.Unlock()

	if vs.slashedCounts == nil {
		vs.slashedCounts = make(map[string]uint64)
	}
	if vs.appliedSlashes == nil {
		vs.appliedSlashes = make(map[string]bool)
	}

	var total uint64
	for _, v := range vs.validators {
		key := crypto.ToHex(v.Address)
		if p, ok := st.Powers[key]; ok {
			v.VotingPower = p
		}
		if sc, ok := st.SlashedCounts[key]; ok {
			vs.slashedCounts[key] = sc
		}
		var carry uint64
		total, carry = bits.Add64(total, v.VotingPower, 0)
		if carry != 0 {
			return errors.New("restored validator total voting power overflow")
		}
	}
	for _, evKey := range st.AppliedSlashes {
		if evKey != "" {
			vs.appliedSlashes[evKey] = true
		}
	}
	vs.totalPower = total
	return nil
}

// RebalanceEpoch deterministically updates each validator's VotingPower from its base power
// plus delegated stake tiers minus cumulative slash penalties.
func (vs *ValidatorSet) RebalanceEpoch(dm *DelegationManager, stakePerVote uint64) {
	if vs == nil {
		return
	}
	if stakePerVote == 0 {
		stakePerVote = DefaultStakePerVote
	}
	var totals map[string]uint64
	if dm != nil {
		totals = dm.ValidatorTotals()
	}

	vs.mu.Lock()
	defer vs.mu.Unlock()

	var newTotal uint64
	for _, v := range vs.validators {
		key := crypto.ToHex(v.Address)
		base := vs.basePowers[key]
		bonus := uint64(0)
		if totals != nil {
			bonus = totals[key] / stakePerVote
		}
		gross := addSaturating64(base, bonus)
		slashed := vs.slashedCounts[key]
		power := uint64(0)
		if gross > slashed {
			power = gross - slashed
		}
		v.VotingPower = power
		newTotal = addSaturating64(newTotal, power)
	}
	vs.totalPower = newTotal
}

// MarshalConsensusSnapshot encodes ValidatorSet and DelegationManager state cleanly.
func MarshalConsensusSnapshot(vs *ValidatorSet, dm *DelegationManager) ([]byte, error) {
	var snap ConsensusSnapshot
	if vs != nil {
		snap.ValidatorSet = vs.ExportState()
	}
	if dm != nil {
		snap.Delegation = dm.ExportState()
	}
	return json.Marshal(snap)
}

// ApplyConsensusSnapshot decodes and restores ValidatorSet and DelegationManager state.
func ApplyConsensusSnapshot(data []byte, vs *ValidatorSet, dm *DelegationManager) error {
	if len(data) == 0 {
		return nil
	}
	var snap ConsensusSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	if vs != nil {
		if err := vs.RestoreState(snap.ValidatorSet); err != nil {
			return err
		}
	}
	if dm != nil {
		dm.RestoreState(snap.Delegation)
	}
	return nil
}
