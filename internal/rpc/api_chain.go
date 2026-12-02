package rpc

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
)

func (a *API) chainInfo(req *Request) *Response {
	height := a.engine.Height()
	tipHash := ""
	baseFee := core.InitialBaseFee
	gasLimit := core.BlockGasLimit
	if blk := a.engine.BlockByHeight(height - 1); blk != nil {
		tipHash = crypto.ToHex(blk.Hash)
		baseFee = blk.Header.BaseFee
		gasLimit = blk.Header.GasLimit
	}
	validators := a.engine.ValidatorCount()
	if validators == 0 {
		validators = 1
	}
	round := int(a.engine.Round())
	return okResponse(req.ID, &ChainInfo{
		ChainID:             a.effectiveChainIDU32(),
		ChainIdCamel:        fmt.Sprintf("%d", a.effectiveChainID()),
		NetworkID:           a.effectiveChainIDU32(),
		Height:              height,
		TipHash:             tipHash,
		TipHashCamel:        tipHash,
		PeerCount:           a.peersFn(),
		MempoolLen:          a.pool.Len(),
		MempoolSize:         a.pool.Len(),
		Validators:          validators,
		ValidatorAddr:       crypto.AddressToHex(a.engine.ValidatorAddr()),
		Round:               round,
		BaseFee:             baseFee,
		BaseFeeCamel:        baseFee,
		GasLimit:            gasLimit,
		GasLimitCamel:       gasLimit,
		GasTargetRatio:      0.5,
		GasTargetRatioCamel: 0.5,
		Version:             a.version,
		Ticker:              core.Ticker,
	})
}

func (a *API) recentBlocks(req *Request) *Response {
	var count uint64 = 10
	var params []uint64
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err == nil && len(params) > 0 && params[0] > 0 {
			count = params[0]
			if count > 50 {
				count = 50
			}
		}
	}
	height := a.engine.Height()
	blocks := make([]*BlockInfo, 0, count)
	if height == 0 {
		return okResponse(req.ID, blocks)
	}
	start := height - 1
	var end uint64
	if start >= count-1 {
		end = start - (count - 1)
	}
	for h := start; ; h-- {
		blk := a.engine.BlockByHeight(h)
		if blk != nil {
			blocks = append(blocks, blockToInfo(blk))
		}
		if h == end || h == 0 {
			break
		}
	}
	return okResponse(req.ID, blocks)
}

func (a *API) blockByHeight(req *Request) *Response {
	var height uint64
	var intParams []uint64
	if err := json.Unmarshal(req.Params, &intParams); err == nil && len(intParams) > 0 {
		height = intParams[0]
	} else {
		var rawParams []interface{}
		if err := json.Unmarshal(req.Params, &rawParams); err == nil && len(rawParams) > 0 {
			switch v := rawParams[0].(type) {
			case float64:
				if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v >= float64(math.MaxUint64) {
					return errResponse(req.ID, CodeInvalidParams, "height out of uint64 range")
				}
				height = uint64(v)
			case string:
				if len(v) >= 2 && (v[:2] == "0x" || v[:2] == "0X") {
					parsed, err := strconv.ParseUint(v[2:], 16, 64)
					if err != nil {
						return errResponse(req.ID, CodeInvalidParams, "invalid hex height: "+err.Error())
					}
					height = parsed
				} else {
					parsed, err := strconv.ParseUint(v, 10, 64)
					if err != nil {
						return errResponse(req.ID, CodeInvalidParams, "invalid height string: "+err.Error())
					}
					height = parsed
				}
			default:
				return errResponse(req.ID, CodeInvalidParams, "params: [height uint64|string]")
			}
		} else {
			return errResponse(req.ID, CodeInvalidParams, "params: [height uint64]")
		}
	}
	blk := a.engine.BlockByHeight(height)
	if blk == nil && a.blockStore != nil {
		if stored, err := a.blockStore.GetBlockByHeight(height); err == nil {
			blk = stored
		}
	}
	if blk == nil {
		return errResponse(req.ID, CodeInternalError, "block not found")
	}
	return okResponse(req.ID, blockToInfo(blk))
}

func (a *API) blockByHash(req *Request) *Response {
	var params []string
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [hash hex-string]")
	}
	hash, err := crypto.HexToHash(params[0])
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid hash: "+err.Error())
	}
	if a.blockStore != nil {
		if blk, err := a.blockStore.GetBlock(hash); err == nil && blk != nil {
			return okResponse(req.ID, blockToInfo(blk))
		}
	}
	height := a.engine.Height()
	for h := uint64(0); h < height; h++ {
		blk := a.engine.BlockByHeight(h)
		if blk != nil && blk.Hash == hash {
			return okResponse(req.ID, blockToInfo(blk))
		}
	}
	return errResponse(req.ID, CodeInternalError, "block not found")
}

func (a *API) getBalance(req *Request) *Response {
	var params []string
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [address hex-string]")
	}
	addr, err := crypto.HexToAddress(params[0])
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid address: "+err.Error())
	}
	bal := a.st.GetBalance(addr)
	return okResponse(req.ID, map[string]interface{}{
		"balance_nano_onxc": bal,
		"balance_onxc":      float64(bal) / float64(core.OneONXC),
		"balance":           bal,
	})
}

func (a *API) getShieldedBalance(req *Request) *Response {
	return okResponse(req.ID, map[string]interface{}{
		"shielded_balance_nano_onxc": a.st.GetShieldedBalance(),
		"tree_leaf_count":            a.st.CommitmentTree().LeafCount(),
		"tree_root":                  crypto.ToHex(a.st.CommitmentTreeRoot()),
	})
}

func (a *API) getTurnstileStatus(req *Request) *Response {
	trans := a.st.TotalTransparentSupply()
	shielded := a.st.GetShieldedBalance()
	total := a.st.TotalSupply()
	return okResponse(req.ID, map[string]interface{}{
		"transparent_supply_nano_onxc": trans,
		"shielded_supply_nano_onxc":    shielded,
		"total_supply_nano_onxc":       total,
		"invariant_preserved":          trans+shielded == total,
		"status":                       "SECURE",
	})
}

func (a *API) getTransactionCount(req *Request) *Response {
	var params []string
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [address hex-string]")
	}
	addr, err := crypto.HexToAddress(params[0])
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid address: "+err.Error())
	}
	return okResponse(req.ID, map[string]uint64{
		"nonce": a.st.GetNonce(addr),
	})
}

// sendRawTransaction accepts a hex-encoded gob-serialised Transaction.
func (a *API) sendRawTransaction(req *Request) *Response {
	var params []string
	if err := json.Unmarshal(req.Params, &params); err != nil || len(params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [raw_tx hex-string]")
	}
	rawStr := params[0]
	if len(rawStr) >= 2 && (rawStr[:2] == "0x" || rawStr[:2] == "0X") {
		rawStr = rawStr[2:]
	}
	raw, err := hex.DecodeString(rawStr)
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid hex: "+err.Error())
	}
	tx, err := gobDecodeTx(raw)
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "decode tx: "+err.Error())
	}
	if err := tx.ValidateForChain(a.effectiveChainID()); err != nil {
		return errResponse(req.ID, CodeInvalidParams, "tx validation: "+err.Error())
	}
	if a.st != nil && a.engine != nil {
		var tipBaseFee uint64
		if h := a.engine.Height(); h > 0 {
			if tip := a.engine.BlockByHeight(h - 1); tip != nil {
				tipBaseFee = tip.Header.BaseFee
			}
		}
		if err := mempool.ValidateTxState(tx, a.st, tipBaseFee); err != nil {
			return errResponse(req.ID, CodeInvalidParams, "tx state validation: "+err.Error())
		}
	}
	if err := a.pool.Add(tx); err != nil {
		return errResponse(req.ID, CodeInternalError, "mempool: "+err.Error())
	}
	if a.broadcastTxFn != nil {
		a.broadcastTxFn(tx)
	}
	return okResponse(req.ID, map[string]string{
		"tx_hash": crypto.ToHex(tx.Hash),
	})
}

func (a *API) feeEstimate(req *Request) *Response {
	height := a.engine.Height()
	if height == 0 {
		return errResponse(req.ID, CodeInternalError, "no blocks committed yet")
	}
	blk := a.engine.BlockByHeight(height - 1)
	if blk == nil {
		return errResponse(req.ID, CodeInternalError, "tip block not found")
	}
	baseFee := blk.Header.BaseFee

	_, ulTip := core.FeeEstimate(baseFee, core.FeeTierUltraLow)
	_, stdTip := core.FeeEstimate(baseFee, core.FeeTierStandard)
	_, fastTip := core.FeeEstimate(baseFee, core.FeeTierFast)

	return okResponse(req.ID, &FeeEstimateResult{
		BaseFee:          baseFee,
		UltraLowTip:      ulTip,
		StandardTip:      stdTip,
		FastTip:          fastTip,
		TransferUltraLow: core.TransferCostNanoONXC(baseFee, ulTip),
		TransferStandard: core.TransferCostNanoONXC(baseFee, stdTip),
		TransferFast:     core.TransferCostNanoONXC(baseFee, fastTip),
	})
}

func (a *API) gasPrice(req *Request) *Response {
	height := a.engine.Height()
	if height == 0 {
		return okResponse(req.ID, map[string]uint64{"base_fee": core.InitialBaseFee})
	}
	blk := a.engine.BlockByHeight(height - 1)
	if blk == nil {
		return okResponse(req.ID, map[string]uint64{"base_fee": core.InitialBaseFee})
	}
	return okResponse(req.ID, map[string]uint64{"base_fee": blk.Header.BaseFee})
}
