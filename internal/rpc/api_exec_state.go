package rpc

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

type callArgs struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Value string `json:"value"`
	Data  string `json:"data"`
}

// call executes a smart contract query locally without broadcasting a transaction.
func (a *API) call(req *Request) *Response {
	var params []json.RawMessage
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [call_obj, block_num]")
	}
	var args callArgs
	if err := json.Unmarshal(params[0], &args); err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid call object")
	}

	tx := &core.Transaction{
		Type:     core.TxCall,
		GasLimit: 10_000_000,
		GasPrice: 0,
	}

	if args.From != "" {
		addr, err := crypto.HexToAddress(args.From)
		if err != nil {
			return errResponse(req.ID, CodeInvalidParams, "invalid from address: "+err.Error())
		}
		tx.From = addr
	}
	if args.To != "" {
		addr, err := crypto.HexToAddress(args.To)
		if err != nil {
			return errResponse(req.ID, CodeInvalidParams, "invalid to address: "+err.Error())
		}
		tx.To = addr
	}
	if args.Value != "" {
		valStr := args.Value
		var v uint64
		var err error
		if len(valStr) >= 2 && (valStr[:2] == "0x" || valStr[:2] == "0X") {
			v, err = strconv.ParseUint(valStr[2:], 16, 64)
		} else {
			v, err = strconv.ParseUint(valStr, 10, 64)
		}
		if err != nil {
			return errResponse(req.ID, CodeInvalidParams, "invalid call value: "+err.Error())
		}
		tx.Amount = v
	}
	if args.Data != "" {
		data, err := hex.DecodeString(trimHexPrefix(args.Data))
		if err != nil {
			return errResponse(req.ID, CodeInvalidParams, "invalid call data hex: "+err.Error())
		}
		tx.Data = data
	}

	// Create a snapshot to ensure the read-only call does not mutate the node state
	snap := a.st.Snapshot()

	res, err := state.ApplyTransaction(snap, tx, 10_000_000, a.execVM, 0)
	if err != nil {
		return errResponse(req.ID, CodeInternalError, fmt.Sprintf("execution reverted: %v", err))
	}
	if !res.Success || res.Error != nil {
		return errResponse(req.ID, CodeInternalError, fmt.Sprintf("execution reverted: %v", res.Error))
	}

	return okResponse(req.ID, "0x"+hex.EncodeToString(res.ReturnData))
}

func (a *API) getTransactionReceipt(req *Request) *Response {
	var params []string
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [tx_hash hex-string]")
	}
	hash, err := crypto.HexToHash(trimHexPrefix(params[0]))
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid hash: "+err.Error())
	}

	if a.blockStore != nil {
		if rx, err := a.blockStore.GetReceipt(hash); err == nil && rx != nil {
			var fromHex, toHex string
			var effPrice uint64
			if tx, blkH, err := a.blockStore.GetTransaction(hash); err == nil && tx != nil {
				fromHex = "0x" + crypto.AddressToHex(tx.From)
				toHex = "0x" + crypto.AddressToHex(tx.To)
				if blk, bErr := a.blockStore.GetBlockByHeight(blkH); bErr == nil && blk != nil {
					effPrice = blk.Header.BaseFee
				}
			}
			if rx.GasUsed > 0 && rx.FeeCollected > 0 {
				effPrice = rx.FeeCollected / rx.GasUsed
			}
			statusHex := "0x0"
			if rx.Success {
				statusHex = "0x1"
			}
			return okResponse(req.ID, &TxReceipt{
				TransactionHash:   "0x" + crypto.ToHex(rx.TxHash),
				TransactionIndex:  fmt.Sprintf("0x%x", rx.TxIndex),
				BlockHash:         "0x" + crypto.ToHex(rx.BlockHash),
				BlockNumber:       fmt.Sprintf("0x%x", rx.BlockHeight),
				From:              fromHex,
				To:                toHex,
				GasUsed:           fmt.Sprintf("0x%x", rx.GasUsed),
				EffectiveGasPrice: fmt.Sprintf("0x%x", effPrice),
				Status:            statusHex,
				Error:             rx.Error,
			})
		}
	}

	return okResponse(req.ID, nil) // not found
}

func (a *API) getTransactionByHash(req *Request) *Response {
	var params []string
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [tx_hash hex-string]")
	}
	hash, err := crypto.HexToHash(trimHexPrefix(params[0]))
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid hash: "+err.Error())
	}

	if a.blockStore != nil {
		if tx, blkH, err := a.blockStore.GetTransaction(hash); err == nil && tx != nil {
			var ts int64
			if blk, bErr := a.blockStore.GetBlockByHeight(blkH); bErr == nil && blk != nil {
				ts = blk.Header.Timestamp
			}
			return okResponse(req.ID, txToInfo(tx, ts))
		}
		return okResponse(req.ID, nil)
	}

	// Fallback when no persistent BlockStore is attached: bound scan to recent in-memory blocks.
	height := a.engineHeight()
	var start uint64
	if height > consensus.MaxInMemoryChainBlocks {
		start = height - consensus.MaxInMemoryChainBlocks
	}
	for h := start; h < height; h++ {
		blk := a.engine.BlockByHeight(h)
		if blk == nil {
			continue
		}
		for _, tx := range blk.Txs {
			if tx.Hash == hash {
				return okResponse(req.ID, txToInfo(tx, blk.Header.Timestamp))
			}
		}
	}

	return okResponse(req.ID, nil)
}

func (a *API) getCirculatingSupply(req *Request) *Response {
	h := a.engineHeight()
	grossNano := core.CirculatingSupply(h)
	burnedNano := a.cumulativeBurnedFees(h)
	supplyNano := core.NetCirculatingSupply(h, burnedNano)
	return okResponse(req.ID, map[string]interface{}{
		"height":                        h,
		"gross_circulating_supply_nano": grossNano,
		"burned_fees_nano":              burnedNano,
		"circulating_supply_nano":       supplyNano,
		"circulating_supply_onxc":       float64(supplyNano) / float64(core.OneONXC),
		"max_supply_onxc":               float64(core.MaxSupply) / float64(core.OneONXC),
		"ticker":                        core.Ticker,
		"coin_name":                     core.CoinName,
	})
}

func (a *API) getTotalSupply(req *Request) *Response {
	h := a.engineHeight()
	burnedNano := a.cumulativeBurnedFees(h)
	netNano := core.NetCirculatingSupply(h, burnedNano)
	shieldedNano := uint64(0)
	stateSupply := uint64(0)
	if a.st != nil {
		shieldedNano = a.st.GetShieldedBalance()
		stateSupply = a.st.TotalSupply()
	}
	return okResponse(req.ID, map[string]interface{}{
		"total_supply_nano":    netNano,
		"total_supply_onxc":    float64(netNano) / float64(core.OneONXC),
		"max_supply_onxc":      float64(core.MaxSupply) / float64(core.OneONXC),
		"burned_fees_nano":     burnedNano,
		"state_supply_nano":    stateSupply,
		"shielded_supply_nano": shieldedNano,
		"ticker":               core.Ticker,
		"coin_name":            core.CoinName,
	})
}

func (a *API) getTokenomics(req *Request) *Response {
	h := a.engineHeight()
	reward := core.BlockReward(h)
	burnedNano := a.cumulativeBurnedFees(h)
	circ := core.NetCirculatingSupply(h, burnedNano)
	countdown := core.HalvingCountdown(h)
	era := uint64(0)
	if h > 0 {
		era = (h - 1) / core.HalvingInterval
	}
	return okResponse(req.ID, map[string]interface{}{
		"height":                    h,
		"current_block_reward":      reward,
		"current_block_reward_onxc": float64(reward) / float64(core.OneONXC),
		"halving_era":               era,
		"halving_countdown_blocks":  countdown,
		"genesis_premine_onxc":      float64(core.GenesisPremine) / float64(core.OneONXC),
		"treasury_allocation_onxc":  float64(core.TreasuryAllocation) / float64(core.OneONXC),
		"liquidity_reserve_onxc":    float64(core.LiquidityReserve) / float64(core.OneONXC),
		"staking_bootstrap_onxc":    float64(core.StakingBootstrap) / float64(core.OneONXC),
		"circulating_supply_onxc":   float64(circ) / float64(core.OneONXC),
		"max_supply_onxc":           float64(core.MaxSupply) / float64(core.OneONXC),
		"ticker":                    core.Ticker,
		"coin_name":                 core.CoinName,
		"staking_yield_apy_67pct":   core.StakingYieldEstimate(h, 0.67),
	})
}

func (a *API) getStakingInfo(req *Request) *Response {
	h := a.engineHeight()
	validators := 1
	if a.engine != nil {
		if vc := a.engine.ValidatorCount(); vc > 0 {
			validators = vc
		}
	}
	return okResponse(req.ID, map[string]interface{}{
		"height":                  h,
		"target_bonded_ratio":     0.67,
		"estimated_apy_at_50pct":  core.StakingYieldEstimate(h, 0.50),
		"estimated_apy_at_67pct":  core.StakingYieldEstimate(h, 0.67),
		"estimated_apy_at_80pct":  core.StakingYieldEstimate(h, 0.80),
		"active_validators":       validators,
		"unbonding_period_blocks": consensus.DefaultUnbondingDelayBlocks,
	})
}

func (a *API) getDelegations(req *Request) *Response {
	if a.delegationMgr == nil {
		return okResponse(req.ID, []interface{}{})
	}
	var params []string
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [account_address hex-string]")
	}
	addr, err := crypto.HexToAddress(params[0])
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid address: "+err.Error())
	}
	dels := a.delegationMgr.GetDelegations(addr)
	return okResponse(req.ID, dels)
}

func (a *API) getTotalDelegated(req *Request) *Response {
	if a.delegationMgr == nil {
		return okResponse(req.ID, map[string]interface{}{"total_delegated": 0, "total_delegated_onxc": 0.0})
	}
	total := a.delegationMgr.TotalDelegatedStake()
	return okResponse(req.ID, map[string]interface{}{
		"total_delegated":      total,
		"total_delegated_onxc": float64(total) / float64(core.OneONXC),
	})
}
