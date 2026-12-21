package main

import (
	"bytes"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

func TestCreateRecoverUnlockAndSignTransfer_RoundTrip(t *testing.T) {
	created, err := CreateKeystoreJSON("strong-pw-1234", "extra-pass")
	if err != nil {
		t.Fatalf("CreateKeystoreJSON: %v", err)
	}
	if !strings.HasPrefix(created.Address, "0x") || len(created.Address) != 66 {
		t.Fatalf("unexpected address format: %q", created.Address)
	}
	if !strings.HasPrefix(created.BackupPhrase, "onx2-") {
		t.Fatalf("expected onx2 backup phrase, got %q", created.BackupPhrase)
	}
	if strings.Contains(strings.ToLower(created.KeystoreJSON), "private") {
		t.Fatalf("keystore JSON should not embed raw private key label")
	}

	peeked, err := PeekKeystoreAddress(created.KeystoreJSON)
	if err != nil {
		t.Fatalf("PeekKeystoreAddress: %v", err)
	}
	if peeked != created.Address {
		t.Fatalf("peek mismatch: want %s, got %s", created.Address, peeked)
	}

	recovered, err := RecoverKeystoreJSON(created.BackupPhrase, "extra-pass", "rotated-pw-5678")
	if err != nil {
		t.Fatalf("RecoverKeystoreJSON: %v", err)
	}
	if recovered.Address != created.Address {
		t.Fatalf("recovered address mismatch: want %s, got %s", created.Address, recovered.Address)
	}

	unlocked, err := UnlockKeystoreJSON(recovered.KeystoreJSON, "rotated-pw-5678")
	if err != nil {
		t.Fatalf("UnlockKeystoreJSON: %v", err)
	}
	if unlocked.Address != created.Address {
		t.Fatalf("unlock mismatch: want %s, got %s", created.Address, unlocked.Address)
	}
	if _, err := UnlockKeystoreJSON(recovered.KeystoreJSON, "wrong-password"); err == nil {
		t.Fatal("expected wrong password rejection")
	}

	recipient := "0x" + strings.Repeat("ab", 32)
	req := SignTxRequest{
		TxType:       "transfer",
		KeystoreJSON: recovered.KeystoreJSON,
		Password:     "rotated-pw-5678",
		To:           recipient,
		AmountNano:   "1500000000",
		Nonce:        4,
		GasPrice:     7,
		ChainID:      1,
	}
	reqBytes, _ := json.Marshal(req)
	signed, err := SignTransactionFromKeystore(string(reqBytes))
	if err != nil {
		t.Fatalf("SignTransactionFromKeystore: %v", err)
	}
	if signed.From != created.Address || signed.To != recipient || signed.AmountNano != "1500000000" {
		t.Fatalf("unexpected signed fields: %+v", signed)
	}

	rawBytes, err := hex.DecodeString(strings.TrimPrefix(signed.RawTxHex, "0x"))
	if err != nil {
		t.Fatalf("decode rawTxHex: %v", err)
	}
	var decoded core.Transaction
	if err := gob.NewDecoder(bytes.NewReader(rawBytes)).Decode(&decoded); err != nil {
		t.Fatalf("gob decode: %v", err)
	}
	if err := decoded.ValidateForChain(1); err != nil {
		t.Fatalf("ValidateForChain failed on signed tx: %v", err)
	}
	if "0x"+crypto.ToHex(decoded.Hash) != signed.TxHash {
		t.Fatalf("hash mismatch: want %s, got %s", signed.TxHash, "0x"+crypto.ToHex(decoded.Hash))
	}
}

func TestWalletBridge_ValidationErrors(t *testing.T) {
	if _, err := CreateKeystoreJSON("short", ""); err == nil {
		t.Fatal("expected short password rejection")
	}
	if _, err := RecoverKeystoreJSON("onx2-bad", "", "strong-pw-1234"); err == nil {
		t.Fatal("expected invalid phrase rejection")
	}
	if _, err := PeekKeystoreAddress(`{"address":"invalid"}`); err == nil {
		t.Fatal("expected invalid address rejection")
	}
	if _, err := SignTransactionFromKeystore(`{"chainId":0}`); err == nil {
		t.Fatal("expected chainId=0 validation error")
	}
}

func TestSignTransactionFromKeystore_PaymentMemoAndValidation(t *testing.T) {
	created, err := CreateKeystoreJSON("strong-pw-1234", "")
	if err != nil {
		t.Fatalf("CreateKeystoreJSON: %v", err)
	}
	recipient := "0x" + strings.Repeat("cd", 32)
	memo := "pi_checkout_9988"

	reqBytes, _ := json.Marshal(SignTxRequest{
		TxType:       "transfer",
		KeystoreJSON: created.KeystoreJSON,
		Password:     "strong-pw-1234",
		To:           recipient,
		AmountNano:   "2000000000",
		Nonce:        0,
		GasPrice:     10,
		ChainID:      1,
		Memo:         memo,
	})
	signed, err := SignTransactionFromKeystore(string(reqBytes))
	if err != nil {
		t.Fatalf("SignTransactionFromKeystore with memo: %v", err)
	}

	rawBytes, err := hex.DecodeString(strings.TrimPrefix(signed.RawTxHex, "0x"))
	if err != nil {
		t.Fatalf("decode rawTxHex: %v", err)
	}
	var decoded core.Transaction
	if err := gob.NewDecoder(bytes.NewReader(rawBytes)).Decode(&decoded); err != nil {
		t.Fatalf("gob decode: %v", err)
	}
	if string(decoded.Data) != memo {
		t.Fatalf("expected memo %q, got %q", memo, string(decoded.Data))
	}
	if err := decoded.ValidateForChain(1); err != nil {
		t.Fatalf("ValidateForChain failed on memo tx: %v", err)
	}

	// Oversized memo rejected
	tooLongReq, _ := json.Marshal(SignTxRequest{
		TxType:       "transfer",
		KeystoreJSON: created.KeystoreJSON,
		Password:     "strong-pw-1234",
		To:           recipient,
		AmountNano:   "1000000000",
		Nonce:        1,
		GasPrice:     10,
		ChainID:      1,
		Memo:         strings.Repeat("a", 257),
	})
	if _, err := SignTransactionFromKeystore(string(tooLongReq)); err == nil {
		t.Fatal("expected oversized memo rejection")
	}

	// Conflicting memo + dataHex rejected
	bothReq, _ := json.Marshal(SignTxRequest{
		TxType:       "transfer",
		KeystoreJSON: created.KeystoreJSON,
		Password:     "strong-pw-1234",
		To:           recipient,
		AmountNano:   "1000000000",
		Nonce:        1,
		GasPrice:     10,
		ChainID:      1,
		Memo:         "abc",
		DataHex:      "0x616263",
	})
	if _, err := SignTransactionFromKeystore(string(bothReq)); err == nil {
		t.Fatal("expected conflicting memo/dataHex rejection")
	}
}
