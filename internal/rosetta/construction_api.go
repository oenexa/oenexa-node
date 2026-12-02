package rosetta

import (
	"bytes"
	"encoding/gob"
	"encoding/hex"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// POST /construction/derive
func (h *Handler) handleConstructionDerive(w http.ResponseWriter, r *http.Request) {
	var req ConstructionDeriveRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	pubBytes, err := hex.DecodeString(strings.TrimPrefix(req.PublicKey.HexBytes, "0x"))
	if err != nil || len(pubBytes) != crypto.PublicKeySize {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	addr := crypto.DeriveAddress(pubBytes)
	resp := &ConstructionDeriveResponse{
		AccountIdentifier: &AccountIdentifier{
			Address: crypto.ToHex(addr),
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /construction/preprocess
func (h *Handler) handleConstructionPreprocess(w http.ResponseWriter, r *http.Request) {
	var req ConstructionPreprocessRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	var sender string
	for _, op := range req.Operations {
		if op.Amount != nil && strings.HasPrefix(op.Amount.Value, "-") && op.Account != nil {
			sender = op.Account.Address
			break
		}
	}

	resp := &ConstructionPreprocessResponse{
		Options: map[string]interface{}{
			"from": sender,
		},
		RequiredPublicKeys: []*AccountIdentifier{
			{Address: sender},
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /construction/metadata
func (h *Handler) handleConstructionMetadata(w http.ResponseWriter, r *http.Request) {
	var req ConstructionMetadataRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	senderHex, _ := req.Options["from"].(string)
	senderAddr, err := crypto.HexToAddress(senderHex)
	if err != nil {
		h.writeError(w, ErrInvalidAccount)
		return
	}

	var nonce uint64
	if h.state != nil {
		if acc := h.state.GetAccount(senderAddr); acc != nil {
			nonce = acc.Nonce
		}
	}

	baseFee := uint64(core.InitialBaseFee)
	if h.engine != nil {
		if tipH := h.engine.Height(); tipH > 0 {
			if tip := h.engine.BlockByHeight(tipH - 1); tip != nil && tip.Header.BaseFee > 0 {
				baseFee = tip.Header.BaseFee
			}
		}
	}
	gasPrice := baseFee + 5
	if gasPrice < core.MinGasPrice {
		gasPrice = core.MinGasPrice
	}
	suggestedFee := gasPrice * core.GasTransfer
	metadata := map[string]interface{}{
		"nonce":     nonce,
		"gas_price": gasPrice,
		"gas_limit": core.GasTransfer,
	}
	if pubKey, ok := req.Options["public_key"]; ok {
		metadata["public_key"] = pubKey
	}

	resp := &ConstructionMetadataResponse{
		Metadata: metadata,
		SuggestedFee: []*Amount{
			{
				Value: strconv.FormatUint(suggestedFee, 10),
				Currency: Currency{
					Symbol:   CurrencySymbol,
					Decimals: CurrencyDecimals,
				},
			},
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /construction/payloads
func (h *Handler) handleConstructionPayloads(w http.ResponseWriter, r *http.Request) {
	var req ConstructionPayloadsRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	var fromAddr, toAddr [crypto.AddressSize]byte
	var amount uint64
	for _, op := range req.Operations {
		if op.Amount == nil || op.Account == nil {
			continue
		}
		if strings.HasPrefix(op.Amount.Value, "-") {
			addr, err := crypto.HexToAddress(op.Account.Address)
			if err != nil {
				h.writeError(w, ErrInvalidAccount)
				return
			}
			fromAddr = addr
		} else {
			addr, err := crypto.HexToAddress(op.Account.Address)
			if err != nil {
				h.writeError(w, ErrInvalidAccount)
				return
			}
			toAddr = addr
			v, err := strconv.ParseUint(op.Amount.Value, 10, 64)
			if err != nil {
				h.writeError(w, ErrInvalidPayload)
				return
			}
			amount = v
		}
	}

	var nonce, gasPrice uint64 = 0, core.MinGasPrice
	if n, ok := req.Metadata["nonce"].(float64); ok {
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n >= float64(math.MaxUint64) {
			h.writeError(w, ErrInvalidPayload)
			return
		}
		nonce = uint64(n)
	}
	if gp, ok := req.Metadata["gas_price"].(float64); ok {
		if math.IsNaN(gp) || math.IsInf(gp, 0) || gp < 0 || gp >= float64(math.MaxUint64) {
			h.writeError(w, ErrInvalidPayload)
			return
		}
		gasPrice = uint64(gp)
	}

	var pubBytes []byte
	if pkStr, ok := req.Metadata["public_key"].(string); ok {
		decoded, err := hex.DecodeString(strings.TrimPrefix(pkStr, "0x"))
		if err != nil {
			h.writeError(w, ErrInvalidPayload)
			return
		}
		pubBytes = decoded
	}
	if len(pubBytes) != crypto.PublicKeySize {
		pubBytes = make([]byte, crypto.PublicKeySize)
	} else {
		fromAddr = crypto.DeriveAddress(pubBytes)
	}

	tx := core.NewTransfer(fromAddr, toAddr, pubBytes, nonce, amount, gasPrice)
	if ts, ok := req.Metadata["timestamp"].(float64); ok {
		if math.IsNaN(ts) || math.IsInf(ts, 0) || ts < 0 || ts >= float64(math.MaxInt64) {
			h.writeError(w, ErrInvalidPayload)
			return
		}
		tx.Timestamp = int64(ts)
	}

	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(tx); err != nil {
		h.writeError(w, ErrInternal)
		return
	}
	unsignedTxHex := hex.EncodeToString(buf.Bytes())

	payloadHex := hex.EncodeToString(tx.SigningPayload())

	resp := &ConstructionPayloadsResponse{
		UnsignedTransaction: unsignedTxHex,
		Payloads: []*SigningPayload{
			{
				AccountIdentifier: &AccountIdentifier{Address: crypto.ToHex(fromAddr)},
				HexBytes:          payloadHex,
				SignatureType:     "dilithium",
			},
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /construction/combine
func (h *Handler) handleConstructionCombine(w http.ResponseWriter, r *http.Request) {
	var req ConstructionCombineRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	raw, err := hex.DecodeString(req.UnsignedTransaction)
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	var tx core.Transaction
	if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&tx); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	if len(req.Signatures) == 0 || req.Signatures[0] == nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	sigBytes, err := hex.DecodeString(strings.TrimPrefix(req.Signatures[0].HexBytes, "0x"))
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	pubBytes, err := hex.DecodeString(strings.TrimPrefix(req.Signatures[0].PublicKey.HexBytes, "0x"))
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	if len(pubBytes) == crypto.PublicKeySize {
		tx.PublicKey = pubBytes
		tx.From = crypto.DeriveAddress(pubBytes)
	}
	tx.Signature = sigBytes
	if err := tx.BasicValidate(); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	tx.Hash = tx.ComputeHash()

	var out bytes.Buffer
	if err := gob.NewEncoder(&out).Encode(&tx); err != nil {
		h.writeError(w, ErrInternal)
		return
	}

	resp := &ConstructionCombineResponse{
		SignedTransaction: hex.EncodeToString(out.Bytes()),
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /construction/hash
func (h *Handler) handleConstructionHash(w http.ResponseWriter, r *http.Request) {
	var req ConstructionHashRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	raw, err := hex.DecodeString(req.SignedTransaction)
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	var tx core.Transaction
	if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&tx); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	resp := &ConstructionHashResponse{
		TransactionIdentifier: TransactionIdentifier{
			Hash: crypto.ToHex(tx.Hash),
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /construction/submit
func (h *Handler) handleConstructionSubmit(w http.ResponseWriter, r *http.Request) {
	var req ConstructionSubmitRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	raw, err := hex.DecodeString(req.SignedTransaction)
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	var tx core.Transaction
	if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&tx); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	if h.pool != nil {
		if err := h.pool.Add(&tx); err != nil {
			h.writeError(w, ErrBroadcastFailed)
			return
		}
	}

	if h.broadcastFn != nil {
		h.broadcastFn(&tx)
	}

	resp := &ConstructionSubmitResponse{
		TransactionIdentifier: TransactionIdentifier{
			Hash: crypto.ToHex(tx.Hash),
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}
