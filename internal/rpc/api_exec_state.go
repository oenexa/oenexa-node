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
	From     string `json:"from"`
	To       string `json:"to"`
	Value    string `json:"value"`
	Data     string `json:"data"`
	GasLimit string `json:"gasLimit"`
	Gas      string `json:"gas"`
}

func parseFlexUint64(s string) (uint64, error) {
	if len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X") {
		return strconv.ParseUint(s[2:], 16, 64)
	}
	return strconv.ParseUint(s, 10, 64)
}

// call executes a read-only smart contract query locally without mutating node state.
func (a *API) call(req *Request) *Response {
	if a.st == nil {
		return errResponse(req.ID, CodeInternalError, "state unavailable")
	}
	var params []json.RawMessage
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [call_obj, block_num]")
	}
	var args callArgs
	if err := json.Unmarshal(params[0], &args); err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid call object")
	}

	gasLimit := uint64(10_000_000)
	gasStr := args.GasLimit
	if gasStr == "" {
		gasStr = args.Gas
	}
	if gasStr != "" {
		parsedGas, err := parseFlexUint64(gasStr)
		if err != nil || parsedGas == 0 || parsedGas > core.BlockGasLimit {
			return errResponse(req.ID, CodeInvalidParams, "invalid call gasLimit")
		}
		gasLimit = parsedGas
	}

	tx := &core.Transaction{
		Type:     core.TxCall,
		GasLimit: gasLimit,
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
		v, err := parseFlexUint64(args.Value)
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

	// Create a snapshot and populate caller's current nonce so read-only calls work
	// even for accounts with nonce > 0, and enforce ReadOnly VM execution.
	snap := a.st.Snapshot()
	tx.Nonce = snap.GetNonce(tx.From)

	var blkHeight uint64
	var blkTime int64
	if h := a.engineHeight(); h > 0 {
		blkHeight = h - 1
		if tip := a.lookupBlockByHeight(blkHeight); tip != nil {
			blkTime = tip.Header.Timestamp
		}
	}

	res, err := state.ApplyTransactionWithBlockContext(snap, tx, gasLimit, a.execVM, 0, blkHeight, blkTime, true)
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

func (a *API) committedTipHeight() uint64 {
	h := a.engineHeight()
	if h == 0 {
		return 0
	}
	return h - 1
}

func (a *API) getCirculatingSupply(req *Request) *Response {
	h := a.engineHeight()
	tipH := a.committedTipHeight()
	grossNano := core.CirculatingSupply(tipH)
	burnedNano := a.cumulativeBurnedFees(h)
	supplyNano := core.NetCirculatingSupply(tipH, burnedNano)
	return okResponse(req.ID, map[string]interface{}{
		"height":                        tipH,
		"gross_circulating_supply_nano": grossNano,
		"burned_fees_nano":              burnedNano,
		"burned_fees_nano_str":          strconv.FormatUint(burnedNano, 10),
		"circulating_supply_nano":       supplyNano,
		"circulating_supply_nano_str":   strconv.FormatUint(supplyNano, 10),
		"circulating_supply_onxc":       float64(supplyNano) / float64(core.OneONXC),
		"max_supply_nano_str":           strconv.FormatUint(core.MaxSupply, 10),
		"max_supply_onxc":               float64(core.MaxSupply) / float64(core.OneONXC),
		"ticker":                        core.Ticker,
		"coin_name":                     core.CoinName,
	})
}

func (a *API) getTotalSupply(req *Request) *Response {
	h := a.engineHeight()
	tipH := a.committedTipHeight()
	burnedNano := a.cumulativeBurnedFees(h)
	netNano := core.NetCirculatingSupply(tipH, burnedNano)
	shieldedNano := uint64(0)
	stateSupply := uint64(0)
	if a.st != nil {
		shieldedNano = a.st.GetShieldedBalance()
		stateSupply = a.st.TotalSupply()
	}
	return okResponse(req.ID, map[string]interface{}{
		"total_supply_nano":       netNano,
		"total_supply_nano_str":   strconv.FormatUint(netNano, 10),
		"total_supply_onxc":       float64(netNano) / float64(core.OneONXC),
		"max_supply_nano_str":     strconv.FormatUint(core.MaxSupply, 10),
		"max_supply_onxc":         float64(core.MaxSupply) / float64(core.OneONXC),
		"burned_fees_nano":        burnedNano,
		"burned_fees_nano_str":    strconv.FormatUint(burnedNano, 10),
		"state_supply_nano":       stateSupply,
		"state_supply_nano_str":   strconv.FormatUint(stateSupply, 10),
		"shielded_supply_nano":    shieldedNano,
		"shielded_supply_nano_str": strconv.FormatUint(shieldedNano, 10),
		"ticker":                  core.Ticker,
		"coin_name":               core.CoinName,
	})
}

func (a *API) getTokenomics(req *Request) *Response {
	h := a.engineHeight()
	tipH := a.committedTipHeight()
	reward := core.BlockReward(tipH)
	if tipH == 0 {
		reward = core.BlockReward(1)
	}
	burnedNano := a.cumulativeBurnedFees(h)
	circ := core.NetCirculatingSupply(tipH, burnedNano)
	countdown := core.HalvingCountdown(tipH)
	era := uint64(0)
	if tipH > 0 {
		era = (tipH - 1) / core.HalvingInterval
	}
	return okResponse(req.ID, map[string]interface{}{
		"height":                    tipH,
		"current_block_reward":      reward,
		"current_block_reward_onxc": float64(reward) / float64(core.OneONXC),
		"halving_era":               era,
		"halving_countdown_blocks":  countdown,
		"genesis_premine_onxc":      float64(core.GenesisPremine) / float64(core.OneONXC),
		"treasury_allocation_onxc":  float64(core.TreasuryAllocation) / float64(core.OneONXC),
		"liquidity_reserve_onxc":    float64(core.LiquidityReserve) / float64(core.OneONXC),
		"staking_bootstrap_onxc":    float64(core.StakingBootstrap) / float64(core.OneONXC),
		"circulating_supply_nano_str": strconv.FormatUint(circ, 10),
		"circulating_supply_onxc":   float64(circ) / float64(core.OneONXC),
		"burned_fees_nano_str":      strconv.FormatUint(burnedNano, 10),
		"max_supply_onxc":           float64(core.MaxSupply) / float64(core.OneONXC),
		"ticker":                    core.Ticker,
		"coin_name":                 core.CoinName,
		"staking_yield_apy_67pct":   core.StakingYieldEstimate(tipH, 0.67),
	})
}

func (a *API) getStakingInfo(req *Request) *Response {
	tipH := a.committedTipHeight()
	validators := 1
	if a.engine != nil {
		if vc := a.engine.ValidatorCount(); vc > 0 {
			validators = vc
		}
	}
	return okResponse(req.ID, map[string]interface{}{
		"height":                  tipH,
		"target_bonded_ratio":     0.67,
		"estimated_apy_at_50pct":  core.StakingYieldEstimate(tipH, 0.50),
		"estimated_apy_at_67pct":  core.StakingYieldEstimate(tipH, 0.67),
		"estimated_apy_at_80pct":  core.StakingYieldEstimate(tipH, 0.80),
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
