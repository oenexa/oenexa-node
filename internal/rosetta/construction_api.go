package rosetta

import (
	"bytes"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"math"
	"math/bits"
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

	fromAddr, _, _, opErr := validateTransferOperations(req.Operations)
	if opErr != nil {
		var accErr accountParseErr
		if errors.As(opErr, &accErr) {
			h.writeError(w, ErrInvalidAccount)
			return
		}
		h.writeError(w, ErrInvalidPayload)
		return
	}
	sender := crypto.ToHex(fromAddr)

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
	hi, suggestedFee := bits.Mul64(gasPrice, core.GasTransfer)
	if hi != 0 {
		suggestedFee = math.MaxUint64
	}
	metadata := map[string]interface{}{
		"nonce":     nonce,
		"gas_price": gasPrice,
		"gas_limit": core.GasTransfer,
		"chain_id":  core.ChainID,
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

	fromAddr, toAddr, amount, opErr := validateTransferOperations(req.Operations)
	if opErr != nil {
		var accErr accountParseErr
		if errors.As(opErr, &accErr) {
			h.writeError(w, ErrInvalidAccount)
			return
		}
		h.writeError(w, ErrInvalidPayload)
		return
	}

	nonce, _, err := parseMetadataUint64(req.Metadata, "nonce")
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	gasPrice, hasGP, err := parseMetadataUint64(req.Metadata, "gas_price")
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	if !hasGP {
		gasPrice = core.MinGasPrice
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
	if len(pubBytes) > 0 {
		if len(pubBytes) != crypto.PublicKeySize || crypto.DeriveAddress(pubBytes) != fromAddr {
			h.writeError(w, ErrInvalidPayload)
			return
		}
	} else {
		pubBytes = make([]byte, crypto.PublicKeySize)
	}

	tx := core.NewTransfer(fromAddr, toAddr, pubBytes, nonce, amount, gasPrice)
	if ts, hasTS, err := parseMetadataInt64(req.Metadata, "timestamp"); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	} else if hasTS {
		tx.Timestamp = ts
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
