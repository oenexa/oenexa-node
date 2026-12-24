package rpc

import (
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/oenexa/oenexa/internal/crypto"
)

const walletBindingDomainPrefix = "OENEXA:WALLET_BINDING:v1:"

type verifyWalletBindingParams struct {
	PublicKeyHex     string `json:"publicKeyHex"`
	ChallengeMessage string `json:"challengeMessage"`
	SignatureHex     string `json:"signatureHex"`
}

type verifyWalletBindingResult struct {
	Valid            bool   `json:"valid"`
	CanonicalAddress string `json:"canonicalAddress,omitempty"`
	Algorithm        string `json:"algorithm"`
	BindingVersion   string `json:"bindingVersion"`
	Reason           string `json:"reason,omitempty"`
}

func decodeHexParam(raw string) ([]byte, error) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimPrefix(strings.TrimPrefix(cleaned, "0x"), "0X")
	return hex.DecodeString(cleaned)
}

// verifyWalletBindingSignature verifies a domain-separated ML-DSA-65 proof-of-possession signature
// at the node cryptographic boundary so oenexa-core can safely persist verified PQC wallet bindings.
func (a *API) verifyWalletBindingSignature(req *Request) *Response {
	var p verifyWalletBindingParams
	if len(req.Params) == 0 {
		return errResponse(req.ID, CodeInvalidParams, "params object or positional array [publicKeyHex, challengeMessage, signatureHex] is required")
	}
	trimmed := strings.TrimSpace(string(req.Params))
	if strings.HasPrefix(trimmed, "[") {
		var arr []string
		if err := json.Unmarshal(req.Params, &arr); err != nil || len(arr) != 3 {
			return errResponse(req.ID, CodeInvalidParams, "expected [publicKeyHex, challengeMessage, signatureHex]")
		}
		p.PublicKeyHex, p.ChallengeMessage, p.SignatureHex = arr[0], arr[1], arr[2]
	} else {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResponse(req.ID, CodeInvalidParams, "invalid params object: "+err.Error())
		}
	}

	msg := strings.TrimSpace(p.ChallengeMessage)
	if !strings.HasPrefix(msg, walletBindingDomainPrefix) || len(msg) <= len(walletBindingDomainPrefix) {
		return okResponse(req.ID, verifyWalletBindingResult{
			Valid:          false,
			Algorithm:      "ML-DSA-65",
			BindingVersion: "v1",
			Reason:         "invalid domain-separated challenge prefix",
		})
	}

	pubBytes, err := decodeHexParam(p.PublicKeyHex)
	if err != nil || len(pubBytes) != crypto.PublicKeySize {
		return okResponse(req.ID, verifyWalletBindingResult{
			Valid:          false,
			Algorithm:      "ML-DSA-65",
			BindingVersion: "v1",
			Reason:         "invalid ML-DSA-65 public key encoding or length",
		})
	}

	sigBytes, err := decodeHexParam(p.SignatureHex)
	if err != nil || len(sigBytes) != crypto.SignatureSize {
		return okResponse(req.ID, verifyWalletBindingResult{
			Valid:          false,
			Algorithm:      "ML-DSA-65",
			BindingVersion: "v1",
			Reason:         "invalid ML-DSA-65 signature encoding or length",
		})
	}

	valid, err := crypto.Verify(pubBytes, []byte(msg), sigBytes)
	if err != nil || !valid {
		return okResponse(req.ID, verifyWalletBindingResult{
			Valid:          false,
			Algorithm:      "ML-DSA-65",
			BindingVersion: "v1",
			Reason:         "ML-DSA-65 signature verification failed",
		})
	}

	derivedAddr := crypto.Hash256(pubBytes)
	return okResponse(req.ID, verifyWalletBindingResult{
		Valid:            true,
		CanonicalAddress: "0x" + hex.EncodeToString(derivedAddr[:]),
		Algorithm:        "ML-DSA-65",
		BindingVersion:   "v1",
	})
}
