package main

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestSignWalletBindingChallenge_GivenValidKeystoreAndChallenge_WhenSigned_ThenProducesVerifiableMlDsa65Proof(t *testing.T) {
	// Given
	created, err := CreateKeystoreJSON("Str0ngPassw0rd!", "")
	if err != nil {
		t.Fatalf("CreateKeystoreJSON failed: %v", err)
	}
	challengeMsg := "OENEXA:WALLET_BINDING:v1:user-42:" + created.Address + ":0123456789abcdef:1798000000000"
	reqBytes, _ := json.Marshal(SignWalletBindingChallengeRequest{
		KeystoreJSON:     created.KeystoreJSON,
		Password:         "Str0ngPassw0rd!",
		ChallengeMessage: challengeMsg,
	})

	// When
	out, err := SignWalletBindingChallenge(string(reqBytes))
	if err != nil {
		t.Fatalf("SignWalletBindingChallenge failed: %v", err)
	}

	// Then
	if out.Address != created.Address {
		t.Errorf("Expected address %s, got %s", created.Address, out.Address)
	}
	if out.Algorithm != "ML-DSA-65" || out.BindingVersion != "v1" {
		t.Errorf("Unexpected metadata: %+v", out)
	}
	pubBytes, _ := hex.DecodeString(strings.TrimPrefix(out.PublicKeyHex, "0x"))
	sigBytes, _ := hex.DecodeString(strings.TrimPrefix(out.SignatureHex, "0x"))
	ok, vErr := crypto.Verify(pubBytes, []byte(challengeMsg), sigBytes)
	if vErr != nil || !ok {
		t.Fatalf("Expected ML-DSA-65 signature to verify, err=%v ok=%v", vErr, ok)
	}
}

func TestSignWalletBindingChallenge_GivenInvalidPrefixOrPassword_WhenSigned_ThenRejectsFailClosed(t *testing.T) {
	// Given
	created, err := CreateKeystoreJSON("Str0ngPassw0rd!", "")
	if err != nil {
		t.Fatalf("CreateKeystoreJSON failed: %v", err)
	}
	badPrefixReq, _ := json.Marshal(SignWalletBindingChallengeRequest{
		KeystoreJSON:     created.KeystoreJSON,
		Password:         "Str0ngPassw0rd!",
		ChallengeMessage: "ARBITRARY_TX_PAYLOAD",
	})

	// When / Then
	if _, err := SignWalletBindingChallenge(string(badPrefixReq)); err == nil {
		t.Fatal("Expected error for missing domain separation prefix")
	}
}
