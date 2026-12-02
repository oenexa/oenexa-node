package rosetta

import (
	"math"
	"math/bits"
	"net/http"
	"strconv"
	"strings"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// POST /account/balance
func (h *Handler) handleAccountBalance(w http.ResponseWriter, r *http.Request) {
	var req AccountBalanceRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	addr, err := crypto.HexToAddress(req.AccountIdentifier.Address)
	if err != nil {
		h.writeError(w, ErrInvalidAccount)
		return
	}

	height := h.engine.Height()
	var curHash string
	var curHeight int64
	if height > 0 {
		if blk := h.engine.BlockByHeight(height - 1); blk != nil {
			curHash = crypto.ToHex(blk.Hash)
			curHeight = safeHeightToInt64(blk.Header.Height)
		}
	}
	if req.BlockIdentifier != nil {
		if req.BlockIdentifier.Index != nil && *req.BlockIdentifier.Index != curHeight {
			h.writeError(w, ErrBlockNotFound)
			return
		}
		if req.BlockIdentifier.Hash != nil {
			reqH, err := crypto.HexToHash(*req.BlockIdentifier.Hash)
			if err != nil || crypto.ToHex(reqH) != curHash {
				h.writeError(w, ErrBlockNotFound)
				return
			}
		}
	}

	var balance uint64
	if h.state != nil {
		if acc := h.state.GetAccount(addr); acc != nil {
			balance = acc.Balance
		}
	}

	resp := &AccountBalanceResponse{
		BlockIdentifier: BlockIdentifier{
			Index: curHeight,
			Hash:  curHash,
		},
		Balances: []*Amount{
			{
				Value: strconv.FormatUint(balance, 10),
				Currency: Currency{
					Symbol:   CurrencySymbol,
					Decimals: CurrencyDecimals,
				},
			},
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /block
func (h *Handler) handleBlock(w http.ResponseWriter, r *http.Request) {
	var req BlockRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	var targetBlock *core.Block
	if req.BlockIdentifier.Index != nil {
		if *req.BlockIdentifier.Index < 0 {
			h.writeError(w, ErrInvalidPayload)
			return
		}
		hIdx := uint64(*req.BlockIdentifier.Index) // #nosec G115 -- non-negative check above
		targetBlock = h.engine.BlockByHeight(hIdx)
		if targetBlock == nil && h.blockStore != nil {
			if stored, err := h.blockStore.GetBlockByHeight(hIdx); err == nil {
				targetBlock = stored
			}
		}
	} else if req.BlockIdentifier.Hash != nil {
		hash, err := crypto.HexToHash(*req.BlockIdentifier.Hash)
		if err == nil {
			targetBlock = h.engine.BlockByHash(hash)
			if targetBlock == nil && h.blockStore != nil {
				if stored, err := h.blockStore.GetBlock(hash); err == nil {
					targetBlock = stored
				}
			}
		}
	}

	if targetBlock == nil {
		h.writeError(w, ErrBlockNotFound)
		return
	}

	var parentHash string
	var parentIndex int64
	if targetBlock.Header.Height > 0 {
		parentIndex = safeHeightToInt64(targetBlock.Header.Height - 1)
		parentHash = crypto.ToHex(targetBlock.Header.PrevHash)
	} else {
		parentIndex = 0
		parentHash = crypto.ToHex(targetBlock.Hash)
	}

	var rosettaTxs []*Transaction
	for _, tx := range targetBlock.Txs {
		rTx := convertCoreTxToRosetta(tx)
		rosettaTxs = append(rosettaTxs, rTx)
	}

	resp := &BlockResponse{
		Block: &Block{
			BlockIdentifier: BlockIdentifier{
				Index: safeHeightToInt64(targetBlock.Header.Height),
				Hash:  crypto.ToHex(targetBlock.Hash),
			},
			ParentBlockIdentifier: BlockIdentifier{
				Index: parentIndex,
				Hash:  parentHash,
			},
			Timestamp:    targetBlock.Header.Timestamp / 1e6, // ns to ms
			Transactions: rosettaTxs,
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /block/transaction
func (h *Handler) handleBlockTransaction(w http.ResponseWriter, r *http.Request) {
	var req BlockTransactionRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	if req.BlockIdentifier.Index < 0 {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	bIdx := uint64(req.BlockIdentifier.Index) // #nosec G115 -- non-negative check above
	targetBlock := h.engine.BlockByHeight(bIdx)
	if targetBlock == nil && h.blockStore != nil {
		if stored, err := h.blockStore.GetBlockByHeight(bIdx); err == nil {
			targetBlock = stored
		}
	}
	if targetBlock == nil {
		h.writeError(w, ErrBlockNotFound)
		return
	}

	targetHash := strings.TrimPrefix(strings.ToLower(req.TransactionIdentifier.Hash), "0x")
	for _, tx := range targetBlock.Txs {
		if crypto.ToHex(tx.Hash) == targetHash {
			resp := &BlockTransactionResponse{
				Transaction: convertCoreTxToRosetta(tx),
			}
			h.writeJSON(w, http.StatusOK, resp)
			return
		}
	}

	h.writeError(w, ErrTxNotFound)
}

func convertCoreTxToRosetta(tx *core.Transaction) *Transaction {
	succ := "SUCCESS"
	hi, fee := bits.Mul64(tx.GasLimit, tx.GasPrice)
	if hi != 0 {
		fee = math.MaxUint64
	}

	ops := []*Operation{
		{
			OperationIdentifier: OperationIdentifier{Index: 0},
			Type:                "TRANSFER",
			Status:              &succ,
			Account:             &AccountIdentifier{Address: crypto.ToHex(tx.From)},
			Amount: &Amount{
				Value:    "-" + strconv.FormatUint(tx.Amount, 10),
				Currency: Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals},
			},
		},
		{
			OperationIdentifier: OperationIdentifier{Index: 1},
			Type:                "TRANSFER",
			Status:              &succ,
			Account:             &AccountIdentifier{Address: crypto.ToHex(tx.To)},
			Amount: &Amount{
				Value:    strconv.FormatUint(tx.Amount, 10),
				Currency: Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals},
			},
		},
		{
			OperationIdentifier: OperationIdentifier{Index: 2},
			Type:                "FEE",
			Status:              &succ,
			Account:             &AccountIdentifier{Address: crypto.ToHex(tx.From)},
			Amount: &Amount{
				Value:    "-" + strconv.FormatUint(fee, 10),
				Currency: Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals},
			},
		},
	}

	return &Transaction{
		TransactionIdentifier: TransactionIdentifier{
			Hash: crypto.ToHex(tx.Hash),
		},
		Operations: ops,
	}
}
