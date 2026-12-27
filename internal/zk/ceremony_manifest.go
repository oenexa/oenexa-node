package zk

import (
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/consensys/gnark/backend/groth16"
	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	// CeremonyManifestSchema identifies the versioned ONX ZK MPC ceremony and audit manifest.
	CeremonyManifestSchema = "ONX-ZK-CEREMONY-V1"

	// AuditSignatureDomain separates external ZK audit attestations from all other ONX signatures.
	AuditSignatureDomain = "OENEXA-ZK-AUDIT-V1:"

	// DefaultCeremonyManifestFile is the default manifest filename inside a ZK key directory.
	DefaultCeremonyManifestFile = "ceremony_manifest.json"

	maxManifestBytes int64 = 4 * 1024 * 1024
)

// AuditAttestation binds an independent third-party cryptographic audit report
// and its ML-DSA-65 signature to a deterministic ceremony manifest.
type AuditAttestation struct {
	Auditor      string `json:"auditor"`
	ReportSHA3   string `json:"report_sha3"`
	ReportURL    string `json:"report_url,omitempty"`
	SignedAtUnix int64  `json:"signed_at_unix"`
	PubKeyHex    string `json:"pubkey_hex"`
	SignatureHex string `json:"signature_hex"`
}

// CeremonyManifest records a multi-party Groth16 setup ceremony, compiled R1CS digests,
// verifying key pins, and external third-party audit sign-off.
type CeremonyManifest struct {
	SchemaVersion        string             `json:"schema_version"`
	ChainID              uint64             `json:"chain_id"`
	Network              string             `json:"network"`
	CreatedAtUnix        int64              `json:"created_at_unix"`
	Phase1               *Phase1Summary     `json:"phase1"`
	Phase2               []Phase2Summary    `json:"phase2"`
	ShieldedBundleVKSHA3 string             `json:"shielded_bundle_vk_sha3"`
	RollupVKSHA3         string             `json:"rollup_vk_sha3,omitempty"`
	AuditAttestations    []AuditAttestation `json:"audit_attestations,omitempty"`
}

// CeremonyVerifyOptions configures runtime or CLI verification of a CeremonyManifest.
type CeremonyVerifyOptions struct {
	ExpectedChainID      uint64
	ExpectedBundleVKSHA3 string
	TrustedAuditPubKeys  []string
	RequireAudit         bool
	VerifyRollupVK       bool
}

// BuildCeremonyManifest constructs an unsigned CeremonyManifest binding Phase 1/2
// MPC summaries to the verifying keys stored inside keyDir.
func BuildCeremonyManifest(chainID uint64, network string, phase1 *Phase1Summary, phase2 []Phase2Summary, keyDir string) (*CeremonyManifest, error) {
	if phase1 == nil {
		return nil, errors.New("zk manifest: missing phase 1 summary")
	}
	vks, err := LoadShieldedVerifyingKeys(keyDir, "")
	if err != nil {
		return nil, fmt.Errorf("zk manifest: load shielded VKs: %w", err)
	}
	bundleHex, err := vks.DigestHex()
	if err != nil {
		return nil, err
	}
	var rollupHex string
	if rvk, rErr := LoadRollupVerifyingKey(keyDir, ""); rErr == nil {
		raw, err := MarshalVerifyingKey(rvk)
		if err != nil {
			return nil, err
		}
		sum := sha3.Sum256(raw)
		rollupHex = hex.EncodeToString(sum[:])
	}
	return &CeremonyManifest{
		SchemaVersion:        CeremonyManifestSchema,
		ChainID:              chainID,
		Network:              strings.TrimSpace(network),
		CreatedAtUnix:        time.Now().Unix(),
		Phase1:               phase1,
		Phase2:               append([]Phase2Summary(nil), phase2...),
		ShieldedBundleVKSHA3: bundleHex,
		RollupVKSHA3:         rollupHex,
	}, nil
}

// CanonicalPayloadDigest returns the SHA-3-256 digest of the ceremony manifest excluding AuditAttestations.
func (m *CeremonyManifest) CanonicalPayloadDigest() ([32]byte, error) {
	var out [32]byte
	if m == nil {
		return out, errors.New("zk manifest: nil manifest")
	}
	copyM := *m
	copyM.AuditAttestations = nil
	raw, err := json.Marshal(copyM)
	if err != nil {
		return out, fmt.Errorf("zk manifest: canonical marshal: %w", err)
	}
	out = sha3.Sum256(append([]byte("OENEXA-ZK-MANIFEST-V1:"), raw...))
	return out, nil
}

// AttestationSigningMessage builds the domain-separated message signed by an external auditor.
func (m *CeremonyManifest) AttestationSigningMessage(auditor, reportSHA3Hex string, signedAtUnix int64) ([]byte, error) {
	payloadDigest, err := m.CanonicalPayloadDigest()
	if err != nil {
		return nil, err
	}
	reportBytes, ok, err := parseDigestHex(reportSHA3Hex)
	if err != nil || !ok {
		return nil, errors.New("zk manifest: report_sha3 must be a 32-byte hex digest")
	}
	cleanAuditor := strings.TrimSpace(auditor)
	if cleanAuditor == "" {
		return nil, errors.New("zk manifest: auditor identifier is required")
	}
	if signedAtUnix <= 0 {
		return nil, errors.New("zk manifest: signed_at_unix must be positive")
	}
	msg := fmt.Sprintf("%s%s|%s|%s|%s",
		AuditSignatureDomain,
		hex.EncodeToString(payloadDigest[:]),
		cleanAuditor,
		hex.EncodeToString(reportBytes[:]),
		strconv.FormatInt(signedAtUnix, 10),
	)
	return []byte(msg), nil
}

// SignAuditAttestation signs m with an auditor's ML-DSA-65 private key and appends the attestation.
func SignAuditAttestation(m *CeremonyManifest, auditor, reportSHA3Hex, reportURL string, pubKeyBytes, privKeyBytes []byte, signedAtUnix int64) error {
	if m == nil {
		return errors.New("zk manifest: nil manifest")
	}
	if len(pubKeyBytes) != crypto.PublicKeySize {
		return fmt.Errorf("zk manifest: invalid auditor pubkey length %d", len(pubKeyBytes))
	}
	if signedAtUnix <= 0 {
		signedAtUnix = time.Now().Unix()
	}
	msg, err := m.AttestationSigningMessage(auditor, reportSHA3Hex, signedAtUnix)
	if err != nil {
		return err
	}
	sig, err := crypto.Sign(privKeyBytes, msg)
	if err != nil {
		return fmt.Errorf("zk manifest: sign attestation: %w", err)
	}
	if ok, err := crypto.Verify(pubKeyBytes, msg, sig); err != nil || !ok {
		return errors.New("zk manifest: private key does not match provided auditor public key")
	}
	rBytes, _, _ := parseDigestHex(reportSHA3Hex)
	m.AuditAttestations = append(m.AuditAttestations, AuditAttestation{
		Auditor:      strings.TrimSpace(auditor),
		ReportSHA3:   hex.EncodeToString(rBytes[:]),
		ReportURL:    strings.TrimSpace(reportURL),
		SignedAtUnix: signedAtUnix,
		PubKeyHex:    hex.EncodeToString(pubKeyBytes),
		SignatureHex: hex.EncodeToString(sig),
	})
	return nil
}

// WriteCeremonyManifest writes m as formatted JSON with restrictive file permissions (0600).
func WriteCeremonyManifest(path string, m *CeremonyManifest) error {
	if m == nil {
		return errors.New("zk manifest: nil manifest")
	}
	clean := filepath.Clean(path)
	if dir := filepath.Dir(clean); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(clean, append(raw, '\n'), 0o600)
}

// LoadCeremonyManifest reads and parses a bounded ceremony_manifest.json file.
func LoadCeremonyManifest(path string) (*CeremonyManifest, error) {
	clean := filepath.Clean(path)
	dir := filepath.Dir(clean)
	name := filepath.Base(clean)
	raw, err := readBoundedFileWithLimit(dir, name, maxManifestBytes)
	if err != nil {
		return nil, fmt.Errorf("zk manifest: read %s: %w", clean, err)
	}
	var m CeremonyManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("zk manifest: parse %s: %w", clean, err)
	}
	return &m, nil
}

// VerifyCeremonyManifest validates schema, multi-party Phase1/Phase2 transcript bindings,
// compiled R1CS digests, on-disk VerifyingKeys, and (when required or pubkeys are set) ML-DSA-65 audit signatures.
func VerifyCeremonyManifest(m *CeremonyManifest, keyDir string, opts CeremonyVerifyOptions) error {
	if m == nil || m.SchemaVersion != CeremonyManifestSchema || m.Phase1 == nil {
		return errors.New("zk manifest: invalid or incomplete ceremony manifest")
	}
	if opts.ExpectedChainID > 0 && m.ChainID != opts.ExpectedChainID {
		return fmt.Errorf("zk manifest: chain_id %d does not match expected %d", m.ChainID, opts.ExpectedChainID)
	}
	if _, ok, err := parseDigestHex(m.Phase1.CommonsFileSHA3); err != nil || !ok {
		return errors.New("zk manifest: invalid phase 1 commons sha3")
	}
	if _, ok, err := parseDigestHex(m.Phase1.BeaconSHA3); err != nil || !ok {
		return errors.New("zk manifest: invalid phase 1 beacon sha3")
	}
	if opts.RequireAudit && len(m.Phase1.Contributors) < MinMPCContributors {
		return fmt.Errorf("zk manifest: phase 1 requires >= %d independent contributors (got %d)",
			MinMPCContributors, len(m.Phase1.Contributors))
	}

	seen := make(map[string]Phase2Summary, len(m.Phase2))
	for _, p2 := range m.Phase2 {
		if _, dup := seen[p2.Circuit]; dup {
			return fmt.Errorf("zk manifest: duplicate phase 2 summary for %s", p2.Circuit)
		}
		if p2.CommonsSHA3 != m.Phase1.CommonsFileSHA3 {
			return fmt.Errorf("zk manifest: phase 2 circuit %s commons mismatch", p2.Circuit)
		}
		if _, ok, err := parseDigestHex(p2.BeaconSHA3); err != nil || !ok {
			return fmt.Errorf("zk manifest: invalid phase 2 beacon sha3 for %s", p2.Circuit)
		}
		if opts.RequireAudit && len(p2.Contributors) < MinMPCContributors {
			return fmt.Errorf("zk manifest: phase 2 circuit %s requires >= %d contributors (got %d)",
				p2.Circuit, MinMPCContributors, len(p2.Contributors))
		}
		_, csys, err := CompileNamedCircuit(p2.Circuit)
		if err != nil {
			return err
		}
		r1csSum, err := R1CSDigest(csys)
		if err != nil {
			return err
		}
		if !strings.EqualFold(p2.R1CSDigestSHA3, hex.EncodeToString(r1csSum[:])) {
			return fmt.Errorf("zk manifest: circuit %s R1CS digest mismatch against current code", p2.Circuit)
		}
		seen[p2.Circuit] = p2
	}

	vks, err := LoadShieldedVerifyingKeys(keyDir, opts.ExpectedBundleVKSHA3)
	if err != nil {
		return fmt.Errorf("zk manifest: verifying key bundle check failed: %w", err)
	}
	bundleHex, err := vks.DigestHex()
	if err != nil {
		return err
	}
	if !strings.EqualFold(bundleHex, m.ShieldedBundleVKSHA3) {
		return fmt.Errorf("zk manifest: shielded VK bundle mismatch (disk=%s manifest=%s)", bundleHex, m.ShieldedBundleVKSHA3)
	}

	vkMap := map[string]groth16.VerifyingKey{
		CircuitShield:           vks.Shield,
		CircuitUnshield:         vks.Unshield,
		CircuitShieldedTransfer: vks.Transfer,
	}
	for name, vk := range vkMap {
		p2, ok := seen[name]
		if !ok {
			return fmt.Errorf("zk manifest: missing phase 2 record for shielded circuit %s", name)
		}
		if err := verifySingleVKHash(vk, p2.VKSHA3, name); err != nil {
			return err
		}
	}

	if opts.VerifyRollupVK || strings.TrimSpace(m.RollupVKSHA3) != "" {
		rvk, err := LoadRollupVerifyingKey(keyDir, m.RollupVKSHA3)
		if err != nil {
			return fmt.Errorf("zk manifest: rollup VK verification failed: %w", err)
		}
		p2, ok := seen[CircuitRollupTxStep]
		if !ok {
			return errors.New("zk manifest: missing phase 2 record for rollup_tx circuit")
		}
		if err := verifySingleVKHash(rvk, p2.VKSHA3, CircuitRollupTxStep); err != nil {
			return err
		}
	}

	if opts.RequireAudit || len(opts.TrustedAuditPubKeys) > 0 {
		return verifyAuditAttestations(m, opts.TrustedAuditPubKeys)
	}
	return nil
}

func verifySingleVKHash(vk groth16.VerifyingKey, expectedHex, circuit string) error {
	raw, err := MarshalVerifyingKey(vk)
	if err != nil {
		return err
	}
	sum := sha3.Sum256(raw)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), expectedHex) {
		return fmt.Errorf("zk manifest: on-disk verifying key mismatch for circuit %s", circuit)
	}
	return nil
}

func verifyAuditAttestations(m *CeremonyManifest, trustedHex []string) error {
	trusted := make(map[string][]byte, len(trustedHex))
	for _, entry := range trustedHex {
		trimmed := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(entry), "0x"), "0X"))
		if trimmed == "" {
			continue
		}
		raw, err := hex.DecodeString(trimmed)
		if err != nil || len(raw) != crypto.PublicKeySize {
			return fmt.Errorf("zk manifest: invalid trusted audit pubkey hex (%d bytes)", len(raw))
		}
		trusted[trimmed] = raw
	}
	if len(trusted) == 0 {
		return errors.New("zk manifest: audit attestation required but no trusted_audit_pubkeys configured")
	}

	verifiedKeys := make(map[string]struct{})
	for _, att := range m.AuditAttestations {
		pkHex := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(att.PubKeyHex), "0x"), "0X"))
		pub, ok := trusted[pkHex]
		if !ok {
			continue
		}
		sig, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(att.SignatureHex), "0x"), "0X"))
		if err != nil || len(sig) != crypto.SignatureSize {
			return fmt.Errorf("zk manifest: invalid signature encoding from auditor %s", att.Auditor)
		}
		msg, err := m.AttestationSigningMessage(att.Auditor, att.ReportSHA3, att.SignedAtUnix)
		if err != nil {
			return err
		}
		valid, err := crypto.Verify(pub, msg, sig)
		if err != nil || !valid {
			return fmt.Errorf("zk manifest: invalid ML-DSA-65 audit signature for auditor %s", att.Auditor)
		}
		verifiedKeys[pkHex] = struct{}{}
	}
	if len(verifiedKeys) == 0 {
		return errors.New("zk manifest: no valid ML-DSA-65 external audit attestation from trusted_audit_pubkeys")
	}
	return nil
}
