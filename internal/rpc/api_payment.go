package rpc

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

type flexUint64 uint64

func (u *flexUint64) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*u = 0
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") && strings.HasSuffix(trimmed, "\"") {
		unquoted, err := strconv.Unquote(trimmed)
		if err != nil {
			return err
		}
		unquoted = strings.TrimSpace(unquoted)
		if strings.HasPrefix(unquoted, "0x") || strings.HasPrefix(unquoted, "0X") {
			v, err := strconv.ParseUint(unquoted[2:], 16, 64)
			if err != nil {
				return err
			}
			*u = flexUint64(v)
			return nil
		}
		v, err := strconv.ParseUint(unquoted, 10, 64)
		if err != nil {
			return err
		}
		*u = flexUint64(v)
		return nil
	}
	v, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil {
		return err
	}
	*u = flexUint64(v)
	return nil
}

// VerifyPaymentRequest specifies the parameters for atomic L1 payment finality verification.
type VerifyPaymentRequest struct {
	TxHash           string     `json:"tx_hash"`
	ExpectedTo       string     `json:"expected_to"`
	MinAmountNano    flexUint64 `json:"min_amount_nano"`
	ExpectedMemoHex  string     `json:"expected_memo_hex,omitempty"`
	ExpectedMemoUTF8 string     `json:"expected_memo_utf8,omitempty"`
	MinConfirmations uint64     `json:"min_confirmations,omitempty"`
}

// PaymentVerificationResult reports deterministic L1 finality and payment-contract verification.
type PaymentVerificationResult struct {
	Verified      bool    `json:"verified"`
	Finalized     bool    `json:"finalized"`
	Status        string  `json:"status"`
	Reason        string  `json:"reason,omitempty"`
	TxHash        string  `json:"tx_hash"`
	From          string  `json:"from,omitempty"`
	To            string  `json:"to,omitempty"`
	AmountNanoStr string  `json:"amount_nano_onxc,omitempty"`
	AmountOnxc    float64 `json:"amount_onxc,omitempty"`
	BlockHeight   uint64  `json:"block_height,omitempty"`
	BlockHash     string  `json:"block_hash,omitempty"`
	Confirmations uint64  `json:"confirmations"`
	MemoHex       string  `json:"memo_hex,omitempty"`
	MemoUTF8      string  `json:"memo_utf8,omitempty"`
	Timestamp     int64   `json:"timestamp,omitempty"`
}

func printableMemoUTF8(data []byte) string {
	if len(data) == 0 || len(data) > 256 || !utf8.Valid(data) {
		return ""
	}
	for _, r := range string(data) {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return string(data)
}

func formatMemo(data []byte) (memoHex, memoUTF8 string) {
	if len(data) == 0 {
		return "", ""
	}
	return "0x" + hex.EncodeToString(data), printableMemoUTF8(data)
}

func txConfirmations(tipHeight, blockHeight uint64) uint64 {
	if tipHeight > blockHeight {
		return tipHeight - blockHeight
	}
	return 0
}

func (a *API) verifyPayment(req *Request) *Response {
	var rawParams []json.RawMessage
	if err := json.Unmarshal(req.Params, &rawParams); err != nil || len(rawParams) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params: [{tx_hash, expected_to, min_amount_nano, ...}]")
	}
	var args VerifyPaymentRequest
	if err := json.Unmarshal(rawParams[0], &args); err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid verifyPayment request: "+err.Error())
	}

	txHash, err := crypto.HexToHash(strings.TrimSpace(args.TxHash))
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid tx_hash: "+err.Error())
	}
	if txHash == crypto.ZeroHash {
		return errResponse(req.ID, CodeInvalidParams, "tx_hash must not be zero")
	}
	expectedTo, err := crypto.HexToAddress(strings.TrimSpace(args.ExpectedTo))
	if err != nil {
		return errResponse(req.ID, CodeInvalidParams, "invalid expected_to: "+err.Error())
	}
	if expectedTo == [crypto.AddressSize]byte{} {
		return errResponse(req.ID, CodeInvalidParams, "expected_to must not be the zero address")
	}
	minAmount := uint64(args.MinAmountNano)
	if minAmount == 0 {
		return errResponse(req.ID, CodeInvalidParams, "min_amount_nano must be greater than zero")
	}

	var wantMemo []byte
	var checkMemo bool
	if strings.TrimSpace(args.ExpectedMemoHex) != "" {
		decoded, decErr := hex.DecodeString(trimHexPrefix(args.ExpectedMemoHex))
		if decErr != nil {
			return errResponse(req.ID, CodeInvalidParams, "invalid expected_memo_hex: "+decErr.Error())
		}
		if len(decoded) > core.MaxTxDataSize {
			return errResponse(req.ID, CodeInvalidParams, "expected_memo_hex exceeds maximum memo size")
		}
		wantMemo = decoded
		checkMemo = true
	}
	if args.ExpectedMemoUTF8 != "" {
		if len(args.ExpectedMemoUTF8) > core.MaxTxDataSize {
			return errResponse(req.ID, CodeInvalidParams, "expected_memo_utf8 exceeds maximum memo size")
		}
		utf8Bytes := []byte(args.ExpectedMemoUTF8)
		if checkMemo && !bytes.Equal(wantMemo, utf8Bytes) {
			return errResponse(req.ID, CodeInvalidParams, "expected_memo_hex and expected_memo_utf8 conflict")
		}
		wantMemo = utf8Bytes
		checkMemo = true
	}

	minConfs := args.MinConfirmations
	if minConfs == 0 {
		minConfs = 1
	}

	normHash := "0x" + crypto.ToHex(txHash)
	if a.blockStore == nil {
		return okResponse(req.ID, &PaymentVerificationResult{
			Verified:  false,
			Finalized: false,
			Status:    "INDEX_UNAVAILABLE",
			Reason:    "persistent block and receipt store unavailable; fail-closed",
			TxHash:    normHash,
		})
	}

	tx, blkH, txErr := a.blockStore.GetTransaction(txHash)
	if txErr != nil || tx == nil {
		return okResponse(req.ID, &PaymentVerificationResult{
			Verified:  false,
			Finalized: false,
			Status:    "NOT_FOUND",
			Reason:    "transaction not found in committed blocks",
			TxHash:    normHash,
		})
	}

	rcpt, rcptErr := a.blockStore.GetReceipt(txHash)
	if rcptErr != nil || rcpt == nil {
		return okResponse(req.ID, &PaymentVerificationResult{
			Verified:    false,
			Finalized:   false,
			Status:      "RECEIPT_MISSING",
			Reason:      "execution receipt missing; fail-closed",
			TxHash:      normHash,
			BlockHeight: blkH,
		})
	}

	var blkHash string
	var ts int64
	if blk, bErr := a.blockStore.GetBlockByHeight(blkH); bErr == nil && blk != nil {
		blkHash = "0x" + crypto.ToHex(blk.Hash)
		ts = blk.Header.Timestamp
	} else {
		blkHash = "0x" + crypto.ToHex(rcpt.BlockHash)
	}

	tipHeight := a.effectiveTipHeight()
	confs := txConfirmations(tipHeight, blkH)

	res := &PaymentVerificationResult{
		Verified:      false,
		Finalized:     confs >= minConfs,
		Status:        "CONFIRMED",
		TxHash:        normHash,
		From:          "0x" + crypto.AddressToHex(tx.From),
		To:            "0x" + crypto.AddressToHex(tx.To),
		AmountNanoStr: strconv.FormatUint(tx.Amount, 10),
		AmountOnxc:    float64(tx.Amount) / float64(core.OneONXC),
		BlockHeight:   blkH,
		BlockHash:     blkHash,
		Confirmations: confs,
		Timestamp:     ts,
	}
	res.MemoHex, res.MemoUTF8 = formatMemo(tx.Data)

	if !rcpt.Success {
		res.Status = "REVERTED"
		res.Reason = "transaction execution failed: " + rcpt.Error
		return okResponse(req.ID, res)
	}
	if tx.Type != core.TxTransfer {
		res.Status = "INVALID_TX_TYPE"
		res.Reason = fmt.Sprintf("expected transfer transaction (0x01), got 0x%02x", tx.Type)
		return okResponse(req.ID, res)
	}
	if tx.To != expectedTo {
		res.Status = "RECIPIENT_MISMATCH"
		res.Reason = "transaction recipient does not match expected payment address"
		return okResponse(req.ID, res)
	}
	if tx.Amount < minAmount {
		res.Status = "UNDERPAID"
		res.Reason = fmt.Sprintf("received %d nano-ONXC, required at least %d nano-ONXC", tx.Amount, minAmount)
		return okResponse(req.ID, res)
	}
	if checkMemo && !bytes.Equal(tx.Data, wantMemo) {
		res.Status = "MEMO_MISMATCH"
		res.Reason = "transaction memo/data does not match expected payment reference"
		return okResponse(req.ID, res)
	}
	if confs < minConfs {
		res.Status = "INSUFFICIENT_CONFIRMATIONS"
		res.Reason = fmt.Sprintf("confirmations %d below required %d", confs, minConfs)
		return okResponse(req.ID, res)
	}

	res.Verified = true
	res.Finalized = true
	res.Status = "VERIFIED"
	return okResponse(req.ID, res)
}
