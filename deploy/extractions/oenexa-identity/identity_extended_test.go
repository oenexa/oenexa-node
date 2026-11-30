package identity

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestIssueKYCCredential_Extended(t *testing.T) {
	pub, priv, err := GenerateIssuerKey()
	if err != nil {
		t.Fatalf("GenerateIssuerKey: %v", err)
	}

	issuerDID := "did:onxc:issuer-123"
	subjectDID := "did:onxc:subject-456"

	vc, err := IssueKYCCredential(
		priv,
		issuerDID,
		subjectDID,
		"approved",
		"low",
		"US",
	)
	if err != nil {
		t.Fatalf("IssueKYCCredential: %v", err)
	}
	if vc == nil {
		t.Fatal("expected VerifiableCredential, got nil")
	}

	if vc.Proof == nil {
		t.Fatal("Proof is nil")
	}
	if vc.Proof.JWS == "" {
		t.Error("Proof.JWS is empty")
	}

	if _, err := base64.StdEncoding.DecodeString(vc.Proof.JWS); err != nil {
		t.Errorf("Proof.JWS is not valid base64: %v", err)
	}

	if vc.Proof.VerificationMethod == "" {
		t.Error("expected verification method")
	}

	ok, err := VerifyKYCCredential(pub, vc)
	if err != nil || !ok {
		t.Fatalf("VerifyKYCCredential failed: ok=%v err=%v", ok, err)
	}

	// Tampered credential must fail verification.
	vc.CredentialSubject["kycStatus"] = "revoked"
	ok, err = VerifyKYCCredential(pub, vc)
	if err != nil || ok {
		t.Fatalf("expected tampered credential to fail verify: ok=%v err=%v", ok, err)
	}

	// Invalid key size must fail cleanly.
	badKey := make([]byte, 10)
	if _, err := IssueKYCCredential(badKey, "did:onxc:issuer", "did:onxc:subj", "VERIFIED", "LOW", "US"); err == nil {
		t.Error("expected sign error for invalid key size")
	}

	// Marshal failure must fail cleanly.
	origMarshal := JsonMarshal
	JsonMarshal = func(v any) ([]byte, error) {
		return nil, errors.New("marshal error")
	}
	_, err = IssueKYCCredential(priv, "did:onxc:issuer", "did:onxc:subj", "VERIFIED", "LOW", "US")
	if err == nil {
		t.Error("expected marshal error")
	}
	JsonMarshal = origMarshal

	if !strings.Contains(vc.Proof.VerificationMethod, issuerDID) {
		t.Errorf("VerificationMethod %q does not contain issuer %q", vc.Proof.VerificationMethod, issuerDID)
	}
}
