package consensus

import (
	"errors"
	"fmt"
	"math/bits"
	"sort"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

// DistributeBlockReward splits block rewards between the validator operator (commission)
// and active delegators.
func (dm *DelegationManager) DistributeBlockReward(valAddr [crypto.AddressSize]byte, totalReward uint64) uint64 {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	valHex := crypto.ToHex(valAddr)
	pool, exists := dm.validatorPools[valHex]
	if !exists || pool.TotalDelegated == 0 {
		return totalReward // all goes to validator operator
	}

	bps := pool.CommissionBps
	if bps > 10000 {
		bps = 10000
	}
	commission := mulDiv64(totalReward, bps, 10000)
	delegatorsPool := totalReward - commission

	// Distribute to all delegators proportionally to their stake in deterministic order using 128-bit math.
	delKeys := make([]string, 0, len(dm.delegations))
	for k := range dm.delegations {
		delKeys = append(delKeys, k)
	}
	sort.Strings(delKeys)
	for _, delKey := range delKeys {
		userDels := dm.delegations[delKey]
		if d, ok := userDels[valHex]; ok && d.Amount > 0 {
			share := mulDiv64(delegatorsPool, d.Amount, pool.TotalDelegated)
			d.PendingRewards = addSaturating64(d.PendingRewards, share)
		}
	}

	pool.TotalRewardsPaid = addSaturating64(pool.TotalRewardsPaid, delegatorsPool)
	return commission
}

// DistributeBlockRewardFromState splits a validator's funded block reward deterministically
// by debiting the delegator share from valAddr's on-chain state balance so total supply cannot inflate.
func (dm *DelegationManager) DistributeBlockRewardFromState(st *state.DB, valAddr [crypto.AddressSize]byte, totalReward uint64) (uint64, error) {
	if st == nil {
		return 0, errors.New("state DB is nil")
	}
	commission := dm.DistributeBlockReward(valAddr, totalReward)
	delegatorShare := totalReward - commission
	if delegatorShare > 0 {
		valAcc := st.GetAccount(valAddr)
		if valAcc.Balance < delegatorShare {
			return 0, fmt.Errorf("validator %s balance %d below delegator share %d", crypto.ToHex(valAddr), valAcc.Balance, delegatorShare)
		}
		valAcc.Balance -= delegatorShare
		st.SetAccount(valAddr, valAcc)
		vaultAddr := state.BondAccountAddress(valAddr, valAddr)
		vaultAcc := st.GetAccount(vaultAddr)
		newBal, carry := bits.Add64(vaultAcc.Balance, delegatorShare, 0)
		if carry != 0 {
			return 0, errors.New("reward escrow balance overflow")
		}
		vaultAcc.Balance = newBal
		st.SetAccount(vaultAddr, vaultAcc)
	}
	return commission, nil
}

// ClaimRewards transfers accumulated staking rewards into the delegator's account.
func (dm *DelegationManager) ClaimRewards(st *state.DB, delegator [crypto.AddressSize]byte, valAddr [crypto.AddressSize]byte) (uint64, error) {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	delHex := crypto.ToHex(delegator)
	valHex := crypto.ToHex(valAddr)

	userDels := dm.delegations[delHex]
	if userDels == nil || userDels[valHex] == nil {
		return 0, errors.New("no active delegation found")
	}

	del := userDels[valHex]
	reward := del.PendingRewards
	if reward == 0 {
		return 0, nil
	}

	acc := st.GetAccount(delegator)
	if acc == nil {
		acc = &state.Account{}
	}
	newBal, carry := bits.Add64(acc.Balance, reward, 0)
	if carry != 0 {
		return 0, errors.New("integer overflow claiming delegation rewards")
	}
	acc.Balance = newBal
	st.SetAccount(delegator, acc)

	del.PendingRewards = 0
	return reward, nil
}

// SlashValidatorDelegations cuts delegated stakes by penaltyPercent (e.g. 10%) on equivocation.
func (dm *DelegationManager) SlashValidatorDelegations(valAddr [crypto.AddressSize]byte, penaltyPercent uint64) uint64 {
	dm.mu.Lock()
	defer dm.mu.Unlock()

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

// GetDelegations returns all active delegations for an address.
func (dm *DelegationManager) GetDelegations(delegator [crypto.AddressSize]byte) []*Delegation {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	delHex := crypto.ToHex(delegator)
	userDels := dm.delegations[delHex]
	if userDels == nil {
		return nil
	}

	res := make([]*Delegation, 0, len(userDels))
	for _, d := range userDels {
		res = append(res, &Delegation{
			Delegator:      d.Delegator,
			Validator:      d.Validator,
			Amount:         d.Amount,
			InitialHeight:  d.InitialHeight,
			PendingRewards: d.PendingRewards,
		})
	}
	return res
}

// TotalDelegatedStake returns aggregate bonded tokens across all validators.
func (dm *DelegationManager) TotalDelegatedStake() uint64 {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	var total uint64
	for _, pool := range dm.validatorPools {
		total += pool.TotalDelegated
	}
	return total
}
