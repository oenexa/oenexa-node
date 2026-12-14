package consensus

import (
	"sort"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

// DelegationState captures serializable pooled delegation state for persistence across restarts.
type DelegationState struct {
	LastAppliedHeight uint64            `json:"last_applied_height"`
	AppliedEvidence   []string          `json:"applied_evidence,omitempty"`
	Delegations       []*Delegation     `json:"delegations,omitempty"`
	ValidatorPools    []*ValidatorPool  `json:"validator_pools,omitempty"`
	UnbondingQueue    []*UnbondingEntry `json:"unbonding_queue,omitempty"`
}

// ValidatorTotals returns a copy of total delegated nano-ONXC per validator hex address.
func (dm *DelegationManager) ValidatorTotals() map[string]uint64 {
	if dm == nil {
		return nil
	}
	dm.mu.RLock()
	defer dm.mu.RUnlock()
	out := make(map[string]uint64, len(dm.validatorPools))
	for valHex, pool := range dm.validatorPools {
		if pool != nil {
			out[valHex] = pool.TotalDelegated
		}
	}
	return out
}

// LastAppliedHeight returns the highest committed block height synchronized into DelegationManager.
func (dm *DelegationManager) LastAppliedHeight() uint64 {
	if dm == nil {
		return 0
	}
	dm.mu.RLock()
	defer dm.mu.RUnlock()
	return dm.lastAppliedHeight
}

// ApplyCommittedBlock synchronizes committed on-chain TxStake, TxUnstake, and equivocation
// slashing events idempotently into DelegationManager and triggers epoch ValidatorSet rebalances.
func (dm *DelegationManager) ApplyCommittedBlock(
	blk *core.Block,
	results []*state.TxResult,
	epochBlocks uint64,
) {
	if dm == nil || blk == nil || blk.Header.Height == 0 {
		return
	}

	var shouldRebalance bool
	var vs *ValidatorSet

	dm.mu.Lock()
	if blk.Header.Height <= dm.lastAppliedHeight {
		dm.mu.Unlock()
		return
	}
	if dm.appliedEvidence == nil {
		dm.appliedEvidence = make(map[string]bool)
	}

	for i, tx := range blk.Txs {
		if results != nil && i < len(results) && results[i] != nil && !results[i].Success {
			continue
		}
		switch tx.Type {
		case core.TxStake:
			dm.recordStakeLocked(tx.From, tx.To, tx.Amount, blk.Header.Height)
		case core.TxUnstake:
			dm.recordUnstakeLocked(tx.From, tx.To, tx.Amount)
		}
	}

	for _, ev := range blk.Evidence {
		k := EvidenceKey(ev)
		if !dm.appliedEvidence[k] {
			dm.appliedEvidence[k] = true
			dm.slashDelegationsLocked(ev.Voter, 10)
		}
	}

	dm.lastAppliedHeight = blk.Header.Height
	vs = dm.validatorSet
	shouldRebalance = vs != nil && epochBlocks > 0 && blk.Header.Height%epochBlocks == 0
	dm.mu.Unlock()

	if shouldRebalance {
		vs.RebalanceEpoch(dm, DefaultStakePerVote)
	}
}

func (dm *DelegationManager) recordStakeLocked(
	delegator [crypto.AddressSize]byte,
	valAddr [crypto.AddressSize]byte,
	amount uint64,
	height uint64,
) {
	if amount == 0 {
		return
	}
	delHex := crypto.ToHex(delegator)
	valHex := crypto.ToHex(valAddr)
	if dm.delegations[delHex] == nil {
		dm.delegations[delHex] = make(map[string]*Delegation)
	}
	if existing, ok := dm.delegations[delHex][valHex]; ok {
		existing.Amount = addSaturating64(existing.Amount, amount)
	} else {
		dm.delegations[delHex][valHex] = &Delegation{
			Delegator:     delegator,
			Validator:     valAddr,
			Amount:        amount,
			InitialHeight: height,
		}
	}
	pool, exists := dm.validatorPools[valHex]
	if !exists {
		pool = &ValidatorPool{
			ValidatorAddr: valAddr,
			CommissionBps: DefaultCommissionBps,
		}
		dm.validatorPools[valHex] = pool
	}
	pool.TotalDelegated = addSaturating64(pool.TotalDelegated, amount)
}

func (dm *DelegationManager) recordUnstakeLocked(
	delegator [crypto.AddressSize]byte,
	valAddr [crypto.AddressSize]byte,
	amount uint64,
) {
	if amount == 0 {
		return
	}
	delHex := crypto.ToHex(delegator)
	valHex := crypto.ToHex(valAddr)

	var removed uint64
	if userDels := dm.delegations[delHex]; userDels != nil {
		if existing := userDels[valHex]; existing != nil {
			if existing.Amount <= amount {
				removed = existing.Amount
				delete(userDels, valHex)
			} else {
				removed = amount
				existing.Amount -= amount
			}
		}
		if len(userDels) == 0 {
			delete(dm.delegations, delHex)
		}
	}
	if pool := dm.validatorPools[valHex]; pool != nil {
		if pool.TotalDelegated > removed {
			pool.TotalDelegated -= removed
		} else {
			pool.TotalDelegated = 0
		}
	}
}

func (dm *DelegationManager) slashDelegationsLocked(valAddr [crypto.AddressSize]byte, penaltyPercent uint64) uint64 {
	valHex := crypto.ToHex(valAddr)
	pool, exists := dm.validatorPools[valHex]
	if !exists || pool.TotalDelegated == 0 {
		return 0
	}
	if penaltyPercent > 100 {
		penaltyPercent = 100
	}
	var totalSlashed uint64
	delKeys := make([]string, 0, len(dm.delegations))
	for k := range dm.delegations {
		delKeys = append(delKeys, k)
	}
	sort.Strings(delKeys)
	for _, delKey := range delKeys {
		userDels := dm.delegations[delKey]
		if d, ok := userDels[valHex]; ok && d.Amount > 0 {
			penalty := mulDiv64(d.Amount, penaltyPercent, 100)
			d.Amount -= penalty
			totalSlashed = addSaturating64(totalSlashed, penalty)
		}
	}
	if pool.TotalDelegated >= totalSlashed {
		pool.TotalDelegated -= totalSlashed
	} else {
		pool.TotalDelegated = 0
	}
	return totalSlashed
}

// ExportState returns a deterministic serializable snapshot of delegation pools and queues.
func (dm *DelegationManager) ExportState() DelegationState {
	if dm == nil {
		return DelegationState{}
	}
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	st := DelegationState{
		LastAppliedHeight: dm.lastAppliedHeight,
		AppliedEvidence:   make([]string, 0, len(dm.appliedEvidence)),
		Delegations:       make([]*Delegation, 0),
		ValidatorPools:    make([]*ValidatorPool, 0, len(dm.validatorPools)),
		UnbondingQueue:    make([]*UnbondingEntry, 0, len(dm.unbondingQueue)),
	}
	for k := range dm.appliedEvidence {
		st.AppliedEvidence = append(st.AppliedEvidence, k)
	}
	sort.Strings(st.AppliedEvidence)

	for _, byVal := range dm.delegations {
		for _, d := range byVal {
			cp := *d
			st.Delegations = append(st.Delegations, &cp)
		}
	}
	sort.Slice(st.Delegations, func(i, j int) bool {
		a, b := st.Delegations[i], st.Delegations[j]
		if a.Delegator != b.Delegator {
			return crypto.ToHex(a.Delegator) < crypto.ToHex(b.Delegator)
		}
		return crypto.ToHex(a.Validator) < crypto.ToHex(b.Validator)
	})

	for _, pool := range dm.validatorPools {
		if pool != nil {
			cp := *pool
			st.ValidatorPools = append(st.ValidatorPools, &cp)
		}
	}
	sort.Slice(st.ValidatorPools, func(i, j int) bool {
		return crypto.ToHex(st.ValidatorPools[i].ValidatorAddr) < crypto.ToHex(st.ValidatorPools[j].ValidatorAddr)
	})

	for _, u := range dm.unbondingQueue {
		if u != nil {
			cp := *u
			st.UnbondingQueue = append(st.UnbondingQueue, &cp)
		}
	}
	return st
}

// RestoreState replaces DelegationManager pools and queues from a persisted snapshot.
func (dm *DelegationManager) RestoreState(st DelegationState) {
	if dm == nil {
		return
	}
	dm.mu.Lock()
	defer dm.mu.Unlock()

	dm.lastAppliedHeight = st.LastAppliedHeight
	dm.appliedEvidence = make(map[string]bool, len(st.AppliedEvidence))
	for _, k := range st.AppliedEvidence {
		if k != "" {
			dm.appliedEvidence[k] = true
		}
	}
	dm.delegations = make(map[string]map[string]*Delegation)
	for _, d := range st.Delegations {
		if d == nil {
			continue
		}
		delHex := crypto.ToHex(d.Delegator)
		valHex := crypto.ToHex(d.Validator)
		if dm.delegations[delHex] == nil {
			dm.delegations[delHex] = make(map[string]*Delegation)
		}
		cp := *d
		dm.delegations[delHex][valHex] = &cp
	}
	dm.validatorPools = make(map[string]*ValidatorPool)
	for _, pool := range st.ValidatorPools {
		if pool == nil {
			continue
		}
		cp := *pool
		dm.validatorPools[crypto.ToHex(pool.ValidatorAddr)] = &cp
	}
	dm.unbondingQueue = make([]*UnbondingEntry, 0, len(st.UnbondingQueue))
	for _, u := range st.UnbondingQueue {
		if u != nil {
			cp := *u
			dm.unbondingQueue = append(dm.unbondingQueue, &cp)
		}
	}
}
