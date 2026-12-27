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

func extractSenderPubKey(publicKeys []*PublicKey, metadata map[string]interface{}, fromAddr [crypto.AddressSize]byte) ([]byte, error) {
	for _, pk := range publicKeys {
		if pk == nil || pk.HexBytes == "" {
			continue
		}
		decoded, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(pk.HexBytes, "0x"), "0X"))
		if err != nil || len(decoded) != crypto.PublicKeySize {
			return nil, errors.New("invalid public_keys entry")
		}
		if crypto.DeriveAddress(decoded) == fromAddr {
			return decoded, nil
		}
	}
	if pkStr, ok := metadata["public_key"].(string); ok && pkStr != "" {
		decoded, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(pkStr, "0x"), "0X"))
		if err != nil || len(decoded) != crypto.PublicKeySize || crypto.DeriveAddress(decoded) != fromAddr {
			return nil, errors.New("invalid metadata public_key")
		}
		return decoded, nil
	}
	return nil, nil
}

// POST /construction/derive
func (h *Handler) handleConstructionDerive(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req ConstructionDeriveRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	pubBytes, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(req.PublicKey.HexBytes, "0x"), "0X"))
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
	if !requirePost(w, r) {
		return
	}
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
	if !requirePost(w, r) {
		return
	}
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

	baseFee := core.InitialBaseFee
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
		"chain_id":  h.effectiveChainID(),
	}
	if pubKey, ok := req.Options["public_key"]; ok {
		metadata["public_key"] = pubKey
	} else if len(req.PublicKeys) > 0 && req.PublicKeys[0] != nil && req.PublicKeys[0].HexBytes != "" {
		metadata["public_key"] = req.PublicKeys[0].HexBytes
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
	if !requirePost(w, r) {
		return
	}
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
	chainID, hasCID, err := parseMetadataUint64(req.Metadata, "chain_id")
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	if !hasCID || chainID == 0 {
		chainID = h.effectiveChainID()
	}

	pubBytes, pkErr := extractSenderPubKey(req.PublicKeys, req.Metadata, fromAddr)
	if pkErr != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	if len(pubBytes) == 0 {
		pubBytes = make([]byte, crypto.PublicKeySize)
	}

	tx := core.NewTransfer(fromAddr, toAddr, pubBytes, nonce, amount, gasPrice)
	tx.ChainID = chainID
	if gl, hasGL, err := parseMetadataUint64(req.Metadata, "gas_limit"); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	} else if hasGL && gl >= core.GasTransfer {
		tx.GasLimit = gl
	}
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
	if !requirePost(w, r) {
		return
	}
	var req ConstructionCombineRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(req.UnsignedTransaction, "0x"), "0X"))
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	tx, err := core.DecodeRawTransaction(raw)
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}

	if len(req.Signatures) != 1 || req.Signatures[0] == nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	sigBytes, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(req.Signatures[0].HexBytes, "0x"), "0X"))
	if err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	pubBytes, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(req.Signatures[0].PublicKey.HexBytes, "0x"), "0X"))
	if err != nil || len(pubBytes) != crypto.PublicKeySize {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	if crypto.DeriveAddress(pubBytes) != tx.From {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	tx.PublicKey = pubBytes
	tx.Signature = sigBytes
	if err := tx.ValidateForChain(h.effectiveChainID()); err != nil {
		h.writeError(w, ErrInvalidPayload)
		return
	}
	tx.Hash = tx.ComputeHash()

	var out bytes.Buffer
	if err := gob.NewEncoder(&out).Encode(tx); err != nil {
		h.writeError(w, ErrInternal)
		return
	}

	resp := &ConstructionCombineResponse{
		SignedTransaction: hex.EncodeToString(out.Bytes()),
	}
	h.writeJSON(w, http.StatusOK, resp)
}
