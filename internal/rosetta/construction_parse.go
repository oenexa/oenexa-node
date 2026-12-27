package rosetta

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

func parseMetadataUint64(m map[string]interface{}, key string) (uint64, bool, error) {
	raw, exists := m[key]
	if !exists || raw == nil {
		return 0, false, nil
	}
	switch v := raw.(type) {
	case json.Number:
		s := v.String()
		if strings.ContainsAny(s, ".eE") {
			return 0, true, fmt.Errorf("%s must be an exact integer", key)
		}
		n, err := strconv.ParseUint(s, 10, 64)
		return n, true, err
	case string:
		n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		return n, true, err
	case uint64:
		return v, true, nil
	case int64:
		if v < 0 {
			return 0, true, fmt.Errorf("%s must be non-negative", key)
		}
		return uint64(v), true, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v >= float64(math.MaxUint64) || math.Trunc(v) != v {
			return 0, true, fmt.Errorf("%s must be a bounded exact integer", key)
		}
		return uint64(v), true, nil
	default:
		return 0, true, fmt.Errorf("unsupported integer type for %s", key)
	}
}

func parseMetadataInt64(m map[string]interface{}, key string) (int64, bool, error) {
	raw, exists := m[key]
	if !exists || raw == nil {
		return 0, false, nil
	}
	switch v := raw.(type) {
	case json.Number:
		s := v.String()
		if strings.ContainsAny(s, ".eE") {
			return 0, true, fmt.Errorf("%s must be an exact integer", key)
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return 0, true, fmt.Errorf("%s must be a valid non-negative int64", key)
		}
		return n, true, nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return 0, true, fmt.Errorf("%s must be a valid non-negative int64", key)
		}
		return n, true, nil
	case int64:
		if v < 0 {
			return 0, true, fmt.Errorf("%s must be non-negative", key)
		}
		return v, true, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v >= float64(math.MaxInt64) || math.Trunc(v) != v {
			return 0, true, fmt.Errorf("%s must be a bounded exact int64", key)
		}
		return int64(v), true, nil
	default:
		return 0, true, fmt.Errorf("unsupported integer type for %s", key)
	}
}

// validateTransferOperations enforces Coinbase Rosetta bilateral symmetry:
// sum(values) == 0 across exact arbitrary-precision integers, valid currency,
// and matching positive/negative transfer endpoints.
func validateTransferOperations(ops []*Operation) (fromAddr, toAddr [crypto.AddressSize]byte, amount uint64, err error) {
	if len(ops) < 2 {
		return fromAddr, toAddr, 0, errors.New("operations must include sender debit and recipient credit")
	}

	netSum := new(big.Int)
	var hasFrom, hasTo bool
	var creditCount, debitCount int

	for _, op := range ops {
		if op == nil || op.Account == nil || op.Amount == nil {
			return fromAddr, toAddr, 0, errors.New("operation missing account or amount")
		}
		if op.Type != "TRANSFER" {
			return fromAddr, toAddr, 0, fmt.Errorf("unsupported construction operation type %q", op.Type)
		}
		if op.Amount.Currency.Symbol != CurrencySymbol || op.Amount.Currency.Decimals != CurrencyDecimals {
			return fromAddr, toAddr, 0, errors.New("unsupported currency")
		}
		addr, aErr := crypto.HexToAddress(op.Account.Address)
		if aErr != nil {
			return fromAddr, toAddr, 0, ErrInvalidAccountErr(aErr)
		}
		val, ok := new(big.Int).SetString(strings.TrimSpace(op.Amount.Value), 10)
		if !ok || val.Sign() == 0 {
			return fromAddr, toAddr, 0, errors.New("invalid non-zero integer amount")
		}
		netSum.Add(netSum, val)
		if val.Sign() < 0 {
			debitCount++
			if !hasFrom {
				fromAddr = addr
				hasFrom = true
			}
		} else {
			creditCount++
			if !hasTo {
				toAddr = addr
				hasTo = true
			}
			if !val.IsUint64() {
				return fromAddr, toAddr, 0, errors.New("credit amount overflows uint64")
			}
			amount = val.Uint64()
		}
	}

	if netSum.Sign() != 0 || debitCount != 1 || creditCount != 1 || !hasFrom || !hasTo {
		return fromAddr, toAddr, 0, errors.New("operations violate bilateral zero-sum invariant")
	}
	return fromAddr, toAddr, amount, nil
}

type accountParseErr struct{ err error }

func ErrInvalidAccountErr(err error) error { return accountParseErr{err: err} }
func (e accountParseErr) Error() string    { return e.err.Error() }

// POST /construction/parse
func (h *Handler) handleConstructionParse(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req ConstructionParseRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(req.Transaction, "0x"), "0X"))
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	tx, err := core.DecodeRawTransaction(raw)
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	var signers []*AccountIdentifier
	if req.Signed {
		if err := tx.ValidateForChain(h.effectiveChainID()); err != nil {
			h.writeError(w, ErrInvalidPayload)
			return
		}
		signers = []*AccountIdentifier{{Address: crypto.ToHex(tx.From)}}
	} else if tx.Type != core.TxTransfer || tx.Version != core.ProtocolVersion || len(tx.Signature) != 0 || tx.GasLimit == 0 || tx.GasPrice < core.MinGasPrice {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	ops := []*Operation{
		{
			OperationIdentifier: OperationIdentifier{Index: 0},
			Type:                "TRANSFER",
			Account:             &AccountIdentifier{Address: crypto.ToHex(tx.From)},
			Amount: &Amount{
				Value:    "-" + strconv.FormatUint(tx.Amount, 10),
				Currency: Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals},
			},
		},
		{
			OperationIdentifier: OperationIdentifier{Index: 1},
			Type:                "TRANSFER",
			Account:             &AccountIdentifier{Address: crypto.ToHex(tx.To)},
			Amount: &Amount{
				Value:    strconv.FormatUint(tx.Amount, 10),
				Currency: Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals},
			},
		},
	}

	resp := &ConstructionParseResponse{
		Operations:               ops,
		AccountIdentifierSigners: signers,
		Metadata: map[string]interface{}{
			"nonce":     tx.Nonce,
			"gas_price": tx.GasPrice,
			"gas_limit": tx.GasLimit,
			"chain_id":  tx.ChainID,
			"timestamp": tx.Timestamp,
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /construction/hash
func (h *Handler) handleConstructionHash(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req ConstructionHashRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(req.SignedTransaction, "0x"), "0X"))
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	tx, err := core.DecodeRawTransaction(raw)
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	if err := tx.ValidateForChain(h.effectiveChainID()); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	resp := &ConstructionHashResponse{
		TransactionIdentifier: TransactionIdentifier{
			Hash: crypto.ToHex(tx.ComputeHash()),
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /construction/submit
func (h *Handler) handleConstructionSubmit(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req ConstructionSubmitRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}
	if h.pool == nil {
		h.writeError(w, ErrInternal)
		return
	}

	raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(req.SignedTransaction, "0x"), "0X"))
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	tx, err := core.DecodeRawTransaction(raw)
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	if err := tx.ValidateForChain(h.effectiveChainID()); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	if h.state != nil {
		var tipBaseFee uint64
		if tipH := h.engineHeight(); tipH > 0 {
			if tip := h.lookupBlockByHeight(tipH - 1); tip != nil {
				tipBaseFee = tip.Header.BaseFee
			}
		}
		if err := h.pool.ValidateTxStateForPool(tx, h.state, tipBaseFee); err != nil {
			h.writeError(w, ErrBroadcastFailed)
			return
		}
	}

	if err := h.pool.Add(tx); err != nil {
		h.writeError(w, ErrBroadcastFailed)
		return
	}

	if h.broadcastFn != nil {
		h.broadcastFn(tx)
	}

	resp := &ConstructionSubmitResponse{
		TransactionIdentifier: TransactionIdentifier{
			Hash: crypto.ToHex(tx.ComputeHash()),
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}
