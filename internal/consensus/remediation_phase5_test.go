package consensus

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase5_PersistentKMSSignerAndHTTPSClient(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}

	// Non-loopback plain http:// endpoint must be rejected.
	if _, err := NewHTTPKMSSignerFn(KMSClientConfig{
		Endpoint: "http://kms.oenexa.com/v1/sign",
		KeyURI:   "kms://onx/validator-1",
	}); err == nil {
		t.Fatal("expected insecure non-loopback HTTP KMS endpoint rejection")
	}

	var signCalls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(wHttp http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer kms-test-token" {
			http.Error(wHttp, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req kmsSignRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(wHttp, "bad json", http.StatusBadRequest)
			return
		}
		if req.KeyURI != "kms://onx/validator-1" {
			http.Error(wHttp, "unknown key_uri", http.StatusNotFound)
			return
		}
		payload, err := base64.StdEncoding.DecodeString(req.PayloadBase64)
		if err != nil {
			http.Error(wHttp, "bad payload", http.StatusBadRequest)
			return
		}
		sig, err := crypto.Sign(w.PrivateKey, payload)
		if err != nil {
			http.Error(wHttp, "sign err", http.StatusInternalServerError)
			return
		}
		signCalls.Add(1)
		_ = json.NewEncoder(wHttp).Encode(kmsSignResponse{
			SignatureBase64: base64.StdEncoding.EncodeToString(sig),
		})
	}))
	defer srv.Close()

	caPath := filepath.Join(t.TempDir(), "kms_ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	remoteFn, err := NewHTTPKMSSignerFn(KMSClientConfig{
		Endpoint:  srv.URL,
		KeyURI:    "kms://onx/validator-1",
		AuthToken: "kms-test-token",
		TLSCACert: caPath,
		Timeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewHTTPKMSSignerFn: %v", err)
	}

	hwmPath := filepath.Join(t.TempDir(), "kms_hwm.json")
	kmsSigner, err := OpenPersistentKMSSigner(w.Address, w.PublicKey, "kms://onx/validator-1", hwmPath, remoteFn)
	if err != nil {
		t.Fatalf("OpenPersistentKMSSigner: %v", err)
	}

	v1 := &Vote{
		Type:      VotePrevote,
		Height:    10,
		Round:     0,
		BlockHash: crypto.Hash256([]byte("block-10")),
		Voter:     w.Address,
		PublicKey: w.PublicKey,
	}
	if err := kmsSigner.SignVote(v1); err != nil {
		t.Fatalf("SignVote via HTTPS KMS: %v", err)
	}
	if err := v1.Verify(); err != nil {
		t.Fatalf("KMS vote signature invalid: %v", err)
	}
	if signCalls.Load() != 1 {
		t.Fatalf("expected 1 remote KMS call, got %d", signCalls.Load())
	}

	// Reopen KMSSigner from persisted HWM file and confirm equivocation & stale votes are blocked.
	kmsRestart, err := OpenPersistentKMSSigner(w.Address, w.PublicKey, "kms://onx/validator-1", hwmPath, remoteFn)
	if err != nil {
		t.Fatalf("reopen OpenPersistentKMSSigner: %v", err)
	}
	vConflict := &Vote{
		Type:      VotePrevote,
		Height:    10,
		Round:     0,
		BlockHash: crypto.Hash256([]byte("block-10-fork")),
		Voter:     w.Address,
		PublicKey: w.PublicKey,
	}
	if err := kmsRestart.SignVote(vConflict); !errors.Is(err, ErrEquivocationPrevented) {
		t.Fatalf("expected ErrEquivocationPrevented after KMS restart, got %v", err)
	}
	vStale := &Vote{
		Type:      VotePrevote,
		Height:    9,
		Round:     0,
		BlockHash: crypto.Hash256([]byte("block-9")),
		Voter:     w.Address,
		PublicKey: w.PublicKey,
	}
	if err := kmsRestart.SignVote(vStale); !errors.Is(err, ErrStaleVote) {
		t.Fatalf("expected ErrStaleVote after KMS restart, got %v", err)
	}
	if signCalls.Load() != 1 {
		t.Fatalf("equivocation/stale vote must block BEFORE dialing KMS; got calls=%d", signCalls.Load())
	}
}
