package rpc

import (
	"encoding/hex"
	"encoding/json"
	"strconv"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	defaultAddrTxLimit = 25
	maxAddrTxLimit     = 100
)

// AddressTxItem is a confirmed L1 transaction returned by onxc_getAddressTransactions.
type AddressTxItem struct {
	Hash          string  `json:"hash"`
	Type          uint8   `json:"type"`
	Direction     string  `json:"direction"`
	Status        string  `json:"status"`
	Nonce         uint64  `json:"nonce"`
	From          string  `json:"from"`
	To            string  `json:"to"`
	AmountNanoStr string  `json:"amount_nano_onxc"`
	AmountOnxc    float64 `json:"amount_onxc"`
	BlockHeight   uint64  `json:"block_height"`
	BlockHash     string  `json:"block_hash,omitempty"`
	Confirmations uint64  `json:"confirmations"`
	Timestamp     int64   `json:"timestamp"`
	MemoHex       string  `json:"memo_hex,omitempty"`
	MemoUTF8      string  `json:"memo_utf8,omitempty"`
}

func (a *API) getAddressTransactions(req *Request) *Response {
	var rawParams []json.RawMessage
	if err := json.Unmarshal(req.Params, &rawParams); err != nil || len(rawParams) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [address hex-string, optional limit]")
	}
	var addrStr string
	if err := json.Unmarshal(rawParams[0], &addrStr); err != nil {
		return errResponse(req.ID, CodeInvalidParams, "params[0] must be address hex-string")
	}
	addr, err := crypto.HexToAddress(addrStr)
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid address: "+err.Error())
	}

	limit := defaultAddrTxLimit
	if len(rawParams) >= 2 {
		var parsedLimit int
		if err := json.Unmarshal(rawParams[1], &parsedLimit); err != nil || parsedLimit <= 0 {
			return errResponse(req.ID, CodeInvalidParams, "params[1] limit must be a positive integer")
		}
		limit = parsedLimit
		if limit > maxAddrTxLimit {
			limit = maxAddrTxLimit
		}
	}

	tipHeight := uint64(0)
	if a.engine != nil {
		tipHeight = a.engine.Height()
	}

	items := make([]*AddressTxItem, 0, limit)
	if a.blockStore != nil {
		if storedTip, _, tErr := a.blockStore.GetTip(); tErr == nil && storedTip+1 > tipHeight {
			tipHeight = storedTip + 1
		}
		indexed, idxErr := a.blockStore.GetTransactionsByAddress(addr, limit)
		if idxErr != nil {
			return errResponse(req.ID, CodeInternalError, "query address transactions: "+idxErr.Error())
		}
		for _, rec := range indexed {
			items = append(items, buildAddressTxItem(
				rec.Tx, addr, rec.BlockHeight, rec.BlockHash, rec.Timestamp,
				tipHeight, rec.Receipt != nil && rec.Receipt.Success, rec.Receipt != nil,
			))
		}
		return okResponse(req.ID, items)
	}

	if a.engine != nil && tipHeight > 0 {
		for h := tipHeight; h > 0 && len(items) < limit; h-- {
			blk := a.engine.BlockByHeight(h - 1)
			if blk == nil {
				continue
			}
			for i := len(blk.Txs) - 1; i >= 0 && len(items) < limit; i-- {
				tx := blk.Txs[i]
				if tx == nil || (tx.From != addr && tx.To != addr) {
					continue
				}
				items = append(items, buildAddressTxItem(
					tx, addr, blk.Header.Height, blk.Hash, blk.Header.Timestamp,
					tipHeight, true, false,
				))
			}
		}
	}
	return okResponse(req.ID, items)
}

func buildAddressTxItem(
	tx *core.Transaction,
	target [crypto.AddressSize]byte,
	blkH uint64,
	blkHash [crypto.HashSize]byte,
	ts int64,
	tipHeight uint64,
	receiptSuccess bool,
	hasReceipt bool,
) *AddressTxItem {
	direction := "INBOUND"
	if tx.From == target && tx.To == target {
		direction = "SELF"
	} else if tx.From == target {
		direction = "OUTBOUND"
	}
	status := "CONFIRMED"
	if hasReceipt {
		if receiptSuccess {
			status = "0x1"
		} else {
			status = "0x0"
		}
	}
	item := &AddressTxItem{
		Hash:          "0x" + crypto.ToHex(tx.Hash),
		Type:          uint8(tx.Type),
		Direction:     direction,
		Status:        status,
		Nonce:         tx.Nonce,
		From:          "0x" + crypto.AddressToHex(tx.From),
		To:            "0x" + crypto.AddressToHex(tx.To),
		AmountNanoStr: strconv.FormatUint(tx.Amount, 10),
		AmountOnxc:    float64(tx.Amount) / float64(core.OneONXC),
		BlockHeight:   blkH,
		Confirmations: txConfirmations(tipHeight, blkH),
		Timestamp:     ts,
	}
	if blkHash != crypto.ZeroHash {
		item.BlockHash = "0x" + crypto.ToHex(blkHash)
	}
	if len(tx.Data) > 0 {
		item.MemoHex = "0x" + hex.EncodeToString(tx.Data)
		item.MemoUTF8 = printableMemoUTF8(tx.Data)
	}
	return item
}
