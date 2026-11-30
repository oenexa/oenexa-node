package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

var (
	// JsonMarshal is exposed for deterministic serialization testing.
	JsonMarshal = json.Marshal
	mldsaScheme = mldsa65.Scheme()
)

// VerifiableCredential represents a W3C Verifiable Credential.
type VerifiableCredential struct {
	Context           []string               `json:"@context"`
	ID                string                 `json:"id"`
	Type              []string               `json:"type"`
	Issuer            string                 `json:"issuer"`
	IssuanceDate      string                 `json:"issuanceDate"`
	ExpirationDate    string                 `json:"expirationDate,omitempty"`
	CredentialSubject map[string]interface{} `json:"credentialSubject"`
	Proof             *Proof                 `json:"proof,omitempty"`
}

// Proof contains the ML-DSA-65 signature encoded as base64 in JWS.
type Proof struct {
	Type               string `json:"type"`
	Created            string `json:"created"`
	ProofPurpose       string `json:"proofPurpose"`
	VerificationMethod string `json:"verificationMethod"`
	JWS                string `json:"jws"`
}

// GenerateIssuerKey creates a fresh ML-DSA-65 issuer keypair for signing credentials.
func GenerateIssuerKey() (pubKey, privKey []byte, err error) {
	pub, priv, err := mldsa65.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	pubBytes, err := pub.MarshalBinary()
	if err != nil {
		return nil, nil, err
	}
	privBytes, err := priv.MarshalBinary()
	if err != nil {
		return nil, nil, err
	}
	return pubBytes, privBytes, nil
}

// IssueKYCCredential creates and signs a new KYC credential using ML-DSA-65.
func IssueKYCCredential(issuerKey []byte, issuerDID, subjectDID, status, riskLevel, jurisdiction string) (*VerifiableCredential, error) {
	priv := new(mldsa65.PrivateKey)
	if err := priv.UnmarshalBinary(issuerKey); err != nil {
		return nil, fmt.Errorf("invalid ML-DSA-65 issuer private key: %w", err)
	}

	vc := &VerifiableCredential{
		Context: []string{
			"https://www.w3.org/2018/credentials/v1",
			"https://schema.oenexa.org/credentials/kyc/v1",
		},
		ID:           fmt.Sprintf("urn:uuid:kyc-%d", time.Now().UnixNano()),
		Type:         []string{"VerifiableCredential", "KYCCredential"},
		Issuer:       issuerDID,
		IssuanceDate: time.Now().UTC().Format(time.RFC3339),
		CredentialSubject: map[string]interface{}{
			"id":           subjectDID,
			"kycStatus":    status,
			"amlRiskLevel": riskLevel,
			"jurisdiction": jurisdiction,
		},
	}

	payload, err := JsonMarshal(vc)
	if err != nil {
		return nil, err
	}

	hash := sha256.Sum256(payload)
	sig := mldsaScheme.Sign(priv, hash[:], nil)

	vc.Proof = &Proof{
		Type:               "MLDSA65Signature2026",
		Created:            time.Now().UTC().Format(time.RFC3339),
		ProofPurpose:       "assertionMethod",
		VerificationMethod: issuerDID + "#keys-1",
		JWS:                base64.StdEncoding.EncodeToString(sig),
	}

	return vc, nil
}

// VerifyKYCCredential verifies the ML-DSA-65 proof over the unsigned credential payload.
func VerifyKYCCredential(pubKey []byte, vc *VerifiableCredential) (bool, error) {
	if vc == nil || vc.Proof == nil {
		return false, errors.New("credential or proof is nil")
	}
	pub := new(mldsa65.PublicKey)
	if err := pub.UnmarshalBinary(pubKey); err != nil {
		return false, fmt.Errorf("invalid ML-DSA-65 issuer public key: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(vc.Proof.JWS)
	if err != nil {
		return false, fmt.Errorf("invalid base64 proof JWS: %w", err)
	}
	if len(sig) != mldsa65.SignatureSize {
		return false, errors.New("invalid ML-DSA-65 signature length")
	}

	unsigned := *vc
	unsigned.Proof = nil
	payload, err := JsonMarshal(&unsigned)
	if err != nil {
		return false, err
	}
	hash := sha256.Sum256(payload)
	return mldsaScheme.Verify(pub, hash[:], sig, nil), nil
}
