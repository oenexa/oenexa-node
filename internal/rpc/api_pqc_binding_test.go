package rpc

import (
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestVerifyWalletBindingSignature_GivenValidAndTamperedMlDsa65Proof_WhenDispatched_ThenReturnsExpectedResult(t *testing.T) {
	// Given: fresh ML-DSA-65 wallet and domain-separated challenge
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("GenerateWallet failed: %v", err)
	}
	canonicalAddr := "0x" + hex.EncodeToString(w.Address[:])
	challenge := "OENEXA:WALLET_BINDING:v1:user-99:" + canonicalAddr + ":abcdef123456:1798000000000"
	sig, err := crypto.Sign(w.PrivateKey, []byte(challenge))
	if err != nil {
		t.Fatalf("crypto.Sign failed: %v", err)
	}

	api := NewAPI(nil, nil, nil, nil, nil, "test")

	// When: valid signature via JSON object params
	paramsBytes, _ := json.Marshal(verifyWalletBindingParams{
		PublicKeyHex:     "0x" + hex.EncodeToString(w.PublicKey),
		ChallengeMessage: challenge,
		SignatureHex:     "0x" + hex.EncodeToString(sig),
	})
	resp := api.Dispatch(&Request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "onxc_verifyWalletBindingSignature", Params: paramsBytes})
	if resp.Error != nil {
		t.Fatalf("Unexpected RPC error: %+v", resp.Error)
	}
	res := resp.Result.(verifyWalletBindingResult)

	// Then
	if !res.Valid || res.CanonicalAddress != canonicalAddr {
		t.Fatalf("Expected valid=true and address=%s, got %+v", canonicalAddr, res)
	}

	// When: tampered challenge message -> valid=false
	tamperedBytes, _ := json.Marshal(verifyWalletBindingParams{
		PublicKeyHex:     "0x" + hex.EncodeToString(w.PublicKey),
		ChallengeMessage: challenge + ":tampered",
		SignatureHex:     "0x" + hex.EncodeToString(sig),
	})
	tamperedResp := api.Dispatch(&Request{JSONRPC: "2.0", ID: json.RawMessage("2"), Method: "onxc_verifyWalletBindingSignature", Params: tamperedBytes})
	tamperedRes := tamperedResp.Result.(verifyWalletBindingResult)
	if tamperedRes.Valid {
		t.Fatal("Expected tampered challenge to fail verification")
	}

	// When: invalid domain prefix -> valid=false
	badPrefixBytes, _ := json.Marshal([]string{"0x" + hex.EncodeToString(w.PublicKey), "NOT_A_BINDING", "0x" + hex.EncodeToString(sig)})
	badPrefixResp := api.Dispatch(&Request{JSONRPC: "2.0", ID: json.RawMessage("3"), Method: "onxc_verifyWalletBindingSignature", Params: badPrefixBytes})
	if badPrefixResp.Result.(verifyWalletBindingResult).Valid {
		t.Fatal("Expected bad domain prefix to fail verification")
	}
}
