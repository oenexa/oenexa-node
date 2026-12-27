package rosetta

import (
	"math"
	"math/bits"
	"net/http"
	"strconv"
	"strings"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

// POST /account/balance
func (h *Handler) handleAccountBalance(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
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

	height := h.engineHeight()
	var curHash string
	var curHeight int64
	if height > 0 {
		if blk := h.lookupBlockByHeight(height - 1); blk != nil {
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

	includeONXC := len(req.Currencies) == 0
	for _, c := range req.Currencies {
		if c != nil && c.Symbol == CurrencySymbol && c.Decimals == CurrencyDecimals {
			includeONXC = true
			break
		}
	}

	balances := make([]*Amount, 0, 1)
	if includeONXC {
		var balance uint64
		if h.state != nil {
			if acc := h.state.GetAccount(addr); acc != nil {
				balance = acc.Balance
			}
		}
		balances = append(balances, &Amount{
			Value: strconv.FormatUint(balance, 10),
			Currency: Currency{
				Symbol:   CurrencySymbol,
				Decimals: CurrencyDecimals,
			},
		})
	}

	resp := &AccountBalanceResponse{
		BlockIdentifier: BlockIdentifier{
			Index: curHeight,
			Hash:  curHash,
		},
		Balances: balances,
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /block
func (h *Handler) handleBlock(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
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
		targetBlock = h.lookupBlockByHeight(hIdx)
		if targetBlock != nil && req.BlockIdentifier.Hash != nil {
			reqHash, hErr := crypto.HexToHash(*req.BlockIdentifier.Hash)
			if hErr != nil || reqHash != targetBlock.Hash {
				h.writeError(w, ErrBlockNotFound)
				return
			}
		}
	} else if req.BlockIdentifier.Hash != nil {
		hash, err := crypto.HexToHash(*req.BlockIdentifier.Hash)
		if err == nil {
			targetBlock = h.lookupBlockByHash(hash)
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

	rosettaTxs := make([]*Transaction, 0, len(targetBlock.Txs)+1)
	var totalValidatorTips uint64
	for _, tx := range targetBlock.Txs {
		if tx == nil {
			continue
		}
		var rx *storage.TxReceipt
		if h.blockStore != nil {
			rx, _ = h.blockStore.GetReceipt(tx.Hash)
		}
		if rx != nil {
			totalValidatorTips += rx.ValidatorTip
		}
		rosettaTxs = append(rosettaTxs, convertCoreTxWithReceipt(tx, rx))
	}

	// Emit validator block reward + priority tips when indexed persistence is active
	// so Rosetta balance reconciliation accounts for validator coinbase issuance.
	if h.blockStore != nil && targetBlock.Header.Height > 0 {
		reward := core.BlockReward(targetBlock.Header.Height)
		totalIncome, carry := bits.Add64(reward, totalValidatorTips, 0)
		if carry == 0 && totalIncome > 0 && targetBlock.Header.ValidatorAddr != ([crypto.AddressSize]byte{}) {
			succ := "SUCCESS"
			rosettaTxs = append(rosettaTxs, &Transaction{
				TransactionIdentifier: TransactionIdentifier{
					Hash: "coinbase:" + crypto.ToHex(targetBlock.Hash),
				},
				Operations: []*Operation{
					{
						OperationIdentifier: OperationIdentifier{Index: 0},
						Type:                "BLOCK_REWARD",
						Status:              &succ,
						Account:             &AccountIdentifier{Address: crypto.ToHex(targetBlock.Header.ValidatorAddr)},
						Amount: &Amount{
							Value:    strconv.FormatUint(totalIncome, 10),
							Currency: Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals},
						},
					},
				},
			})
		}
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
	if !requirePost(w, r) {
		return
	}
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
	targetBlock := h.lookupBlockByHeight(bIdx)
	if targetBlock == nil {
		h.writeError(w, ErrBlockNotFound)
		return
	}
	if req.BlockIdentifier.Hash != "" {
		reqHash, hErr := crypto.HexToHash(req.BlockIdentifier.Hash)
		if hErr != nil || reqHash != targetBlock.Hash {
			h.writeError(w, ErrBlockNotFound)
			return
		}
	}

	targetHash := strings.TrimPrefix(strings.ToLower(req.TransactionIdentifier.Hash), "0x")
	for _, tx := range targetBlock.Txs {
		if tx != nil && crypto.ToHex(tx.Hash) == targetHash {
			var rx *storage.TxReceipt
			if h.blockStore != nil {
				rx, _ = h.blockStore.GetReceipt(tx.Hash)
			}
			resp := &BlockTransactionResponse{
				Transaction: convertCoreTxWithReceipt(tx, rx),
			}
			h.writeJSON(w, http.StatusOK, resp)
			return
		}
	}

	h.writeError(w, ErrTxNotFound)
}

func (h *Handler) convertCoreTxToRosetta(tx *core.Transaction) *Transaction {
	var rx *storage.TxReceipt
	if h != nil && h.blockStore != nil && tx != nil {
		rx, _ = h.blockStore.GetReceipt(tx.Hash)
	}
	return convertCoreTxWithReceipt(tx, rx)
}

func convertCoreTxWithReceipt(tx *core.Transaction, rx *storage.TxReceipt) *Transaction {
	status := "SUCCESS"
	feeStatus := "SUCCESS"
	hi, fee := bits.Mul64(tx.GasLimit, tx.GasPrice)
	if hi != 0 {
		fee = math.MaxUint64
	}
	if rx != nil {
		if !rx.Success {
			status = "REVERTED"
		}
		fee = rx.FeeCollected
	}

	currency := Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals}
	ops := make([]*Operation, 0, 3)
	addOp := func(opType, addr, val string, st string) {
		s := st
		ops = append(ops, &Operation{
			OperationIdentifier: OperationIdentifier{Index: int64(len(ops))},
			Type:                opType,
			Status:              &s,
			Account:             &AccountIdentifier{Address: addr},
			Amount:              &Amount{Value: val, Currency: currency},
		})
	}

	amtStr := strconv.FormatUint(tx.Amount, 10)
	switch tx.Type {
	case core.TxStake:
		bondAddr := state.BondAccountAddress(tx.From, tx.To)
		addOp("STAKE", crypto.ToHex(tx.From), "-"+amtStr, status)
		addOp("STAKE", crypto.ToHex(bondAddr), amtStr, status)
	case core.TxUnstake:
		bondAddr := state.BondAccountAddress(tx.From, tx.To)
		addOp("UNSTAKE", crypto.ToHex(bondAddr), "-"+amtStr, status)
		addOp("UNSTAKE", crypto.ToHex(tx.From), amtStr, status)
	case core.TxShield:
		addOp("SHIELD", crypto.ToHex(tx.From), "-"+amtStr, status)
	case core.TxUnshield:
		addOp("UNSHIELD", crypto.ToHex(tx.To), amtStr, status)
	case core.TxDeploy:
		if tx.Amount > 0 {
			addOp("CONTRACT_DEPLOY", crypto.ToHex(tx.From), "-"+amtStr, status)
		}
	case core.TxCall:
		if tx.Amount > 0 {
			addOp("CONTRACT_CALL", crypto.ToHex(tx.From), "-"+amtStr, status)
			addOp("CONTRACT_CALL", crypto.ToHex(tx.To), amtStr, status)
		}
	default:
		addOp("TRANSFER", crypto.ToHex(tx.From), "-"+amtStr, status)
		addOp("TRANSFER", crypto.ToHex(tx.To), amtStr, status)
	}

	addOp("FEE", crypto.ToHex(tx.From), "-"+strconv.FormatUint(fee, 10), feeStatus)

	return &Transaction{
		TransactionIdentifier: TransactionIdentifier{
			Hash: crypto.ToHex(tx.Hash),
		},
		Operations: ops,
	}
}
