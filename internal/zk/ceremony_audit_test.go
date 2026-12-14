package zk

import (
	"crypto/sha3"
	"encoding/hex"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/consensys/gnark/backend/groth16"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/shielded"
)

func TestAuditAllCircuits_SoundnessAndMetadata(t *testing.T) {
	report, err := AuditAllCircuits()
	if err != nil {
		t.Fatalf("AuditAllCircuits: %v", err)
	}
	if report.SchemaVersion != CircuitAuditReportSchema {
		t.Fatalf("unexpected schema version: %s", report.SchemaVersion)
	}
	if report.AuditStatus != CircuitAuditStatusPending || !report.ExternalAuditRequired {
		t.Fatalf("expected pending external audit status, got status=%s required=%v", report.AuditStatus, report.ExternalAuditRequired)
	}
	if !report.AllPassed || len(report.Circuits) != 4 {
		t.Fatalf("expected all 4 circuit audits to pass, got passed=%v count=%d", report.AllPassed, len(report.Circuits))
	}
	if len(report.ReportDigestSHA3) != 64 {
		t.Fatalf("expected 64-char report digest, got %q", report.ReportDigestSHA3)
	}
	for _, entry := range report.Circuits {
		if !entry.AllProbesPassed || len(entry.SoundnessProbes) < 3 {
			t.Fatalf("circuit %s probes failed: %+v", entry.Name, entry.SoundnessProbes)
		}
		t.Logf("circuit=%s constraints=%d pub=%d sec=%d int=%d N=%d wireCheck=%s r1cs=%s",
			entry.Name, entry.Constraints, entry.PublicVariables, entry.SecretVariables,
			entry.InternalVariables, entry.RequiredPhase1DomainN, entry.UnconstrainedWiresCheck, entry.R1CSDigestSHA3[:16])
	}

	_, s1, err := CompileNamedCircuit(CircuitShield)
	if err != nil {
		t.Fatal(err)
	}
	d1, err := R1CSDigest(s1)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(d1[:]) != report.Circuits[0].R1CSDigestSHA3 {
		t.Fatalf("non-deterministic R1CSDigest for %s", CircuitShield)
	}
}

func TestMPCCeremony_TwoPartyShieldedVerifyAndAuditGate(t *testing.T) {
	tmp := t.TempDir()
	keyDir := filepath.Join(tmp, "keys")

	scs, err := CompileShieldedCS()
	if err != nil {
		t.Fatal(err)
	}
	// Use ShieldCircuit domain (N=4096) for fast CI execution while exercising full 2-party Phase 1 + Phase 2.
	domainN := NextPowerOfTwo(scs.Shield.GetNbConstraints())

	p1Init := filepath.Join(tmp, "p1_0.mpc")
	p1Step1 := filepath.Join(tmp, "p1_1.mpc")
	p1Step2 := filepath.Join(tmp, "p1_2.mpc")
	commonsPath := filepath.Join(tmp, "commons.srs")

	if _, err := InitPhase1(domainN, p1Init); err != nil {
		t.Fatalf("InitPhase1: %v", err)
	}
	if _, _, _, err := ContributePhase1(p1Init, p1Step1); err != nil {
		t.Fatalf("ContributePhase1 step 1: %v", err)
	}
	if _, _, _, err := ContributePhase1(p1Step1, p1Step2); err != nil {
		t.Fatalf("ContributePhase1 step 2: %v", err)
	}

	beacon := []byte("onx-ceremony-drand-round-2026-test-beacon")
	p1Sum, err := FinalizePhase1(domainN, beacon, []string{p1Step1, p1Step2}, commonsPath)
	if err != nil {
		t.Fatalf("FinalizePhase1: %v", err)
	}

	// Fast N=8 adversarial checks for short beacon, out-of-order Phase 1 transcripts, and header corruption.
	tInit := filepath.Join(tmp, "t1_0.mpc")
	tS1 := filepath.Join(tmp, "t1_1.mpc")
	tS2 := filepath.Join(tmp, "t1_2.mpc")
	_, _ = InitPhase1(8, tInit)
	_, _, _, _ = ContributePhase1(tInit, tS1)
	_, _, _, _ = ContributePhase1(tS1, tS2)
	if _, err := FinalizePhase1(8, []byte("short"), []string{tS1, tS2}, filepath.Join(tmp, "bad1.srs")); err == nil {
		t.Fatal("expected short beacon to fail FinalizePhase1")
	}
	if _, err := FinalizePhase1(8, beacon, []string{tS2, tS1}, filepath.Join(tmp, "bad2.srs")); err == nil {
		t.Fatal("expected out-of-order Phase 1 contributors to fail verification")
	}

	// Oversized rollup circuit must return clean error instead of panicking on N=4096 commons.
	if _, _, _, err := InitPhase2(CircuitRollupTxStep, commonsPath, filepath.Join(tmp, "rollup_0.mpc")); err == nil {
		t.Fatal("expected insufficient Phase 1 domain error for rollup_tx circuit")
	}

	initF := filepath.Join(tmp, "shield_0.mpc")
	s1F := filepath.Join(tmp, "shield_1.mpc")
	s2F := filepath.Join(tmp, "shield_2.mpc")
	if _, _, _, err := InitPhase2(CircuitShield, commonsPath, initF); err != nil {
		t.Fatalf("InitPhase2(shield): %v", err)
	}
	if _, _, _, err := ContributePhase2(initF, s1F); err != nil {
		t.Fatalf("ContributePhase2 step 1: %v", err)
	}
	if _, _, _, err := ContributePhase2(s1F, s2F); err != nil {
		t.Fatalf("ContributePhase2 step 2: %v", err)
	}
	shieldSum, err := FinalizePhase2(CircuitShield, commonsPath, beacon, []string{s1F, s2F}, keyDir)
	if err != nil {
		t.Fatalf("FinalizePhase2(shield): %v", err)
	}

	// Seed unshield/transfer keys to complete the 3-key shielded bundle alongside MPC-generated shield.{pk,vk}.
	devKeys, err := SetupDevShieldedKeys()
	if err != nil {
		t.Fatal(err)
	}
	addAuxCircuit := func(name string, pk groth16.ProvingKey, vk groth16.VerifyingKey, csys interface{ GetNbConstraints() int }) Phase2Summary {
		rawPK, _ := MarshalProvingKey(pk)
		rawVK, _ := MarshalVerifyingKey(vk)
		_ = writeKeyFile(keyDir, name+".pk", rawPK)
		_ = writeKeyFile(keyDir, name+".vk", rawVK)
		pkSum := sha3.Sum256(rawPK)
		vkSum := sha3.Sum256(rawVK)
		var rSum [32]byte
		switch name {
		case CircuitUnshield:
			rSum, _ = R1CSDigest(devKeys.CS.Unshield)
		case CircuitShieldedTransfer:
			rSum, _ = R1CSDigest(devKeys.CS.Transfer)
		default:
			rSum, _ = R1CSDigest(devKeys.CS.Shield)
		}
		return Phase2Summary{
			Circuit:        name,
			R1CSDigestSHA3: hex.EncodeToString(rSum[:]),
			CommonsSHA3:    p1Sum.CommonsFileSHA3,
			BeaconSHA3:     p1Sum.BeaconSHA3,
			PKSHA3:         hex.EncodeToString(pkSum[:]),
			VKSHA3:         hex.EncodeToString(vkSum[:]),
			Contributors:   p1Sum.Contributors,
		}
	}
	p2Sums := []Phase2Summary{
		*shieldSum,
		addAuxCircuit(CircuitUnshield, devKeys.PK.Unshield, devKeys.VK.Unshield, devKeys.CS.Unshield),
		addAuxCircuit(CircuitShieldedTransfer, devKeys.PK.Transfer, devKeys.VK.Transfer, devKeys.CS.Transfer),
	}

	// Prove a real Shield transaction using MPC-generated keys and verify with production verifier.
	keys, err := LoadShieldedKeys(keyDir, "")
	if err != nil {
		t.Fatalf("LoadShieldedKeys after MPC: %v", err)
	}
	bundleHex, err := keys.VK.DigestHex()
	if err != nil {
		t.Fatal(err)
	}
	senderW, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	cm, proof, err := ProveShield(keys, 4200, senderW.Address, core.ChainID, big.NewInt(11), big.NewInt(22), big.NewInt(33))
	if err != nil {
		t.Fatalf("ProveShield with MPC keys: %v", err)
	}
	sData, err := shielded.EncodeShieldData(cm, 4200, proof)
	if err != nil {
		t.Fatal(err)
	}
	verifier := NewShieldedZKVerifier(keys.VK)
	shieldTx := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   core.ChainID,
		Type:      core.TxShield,
		From:      senderW.Address,
		Amount:    4200,
		Data:      sData,
		PublicKey: senderW.PublicKey,
	}
	if err := verifier(shieldTx, [32]byte{}, proof); err != nil {
		t.Fatalf("MPC proof rejected by production shielded verifier: %v", err)
	}

	// Assemble CeremonyManifest & verify unsigned vs ML-DSA-65 signed audit enforcement.
	manifest, err := BuildCeremonyManifest(core.ChainID, "testnet", p1Sum, p2Sums, keyDir)
	if err != nil {
		t.Fatalf("BuildCeremonyManifest: %v", err)
	}
	auditorW, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	audPubHex := hex.EncodeToString(auditorW.PublicKey)

	if err := VerifyCeremonyManifest(manifest, keyDir, CeremonyVerifyOptions{ExpectedBundleVKSHA3: bundleHex}); err != nil {
		t.Fatalf("VerifyCeremonyManifest (without require-audit): %v", err)
	}
	if err := VerifyCeremonyManifest(manifest, keyDir, CeremonyVerifyOptions{
		ExpectedBundleVKSHA3: bundleHex,
		TrustedAuditPubKeys:  []string{audPubHex},
		RequireAudit:         true,
	}); err == nil {
		t.Fatal("expected unsigned manifest to fail RequireAudit verification")
	}

	repSum := sha3.Sum256([]byte("independent-cryptographic-audit-report-pdf"))
	repHex := hex.EncodeToString(repSum[:])
	if err := SignAuditAttestation(manifest, "TestAuditLabs", repHex, "https://example.invalid/report.pdf", auditorW.PublicKey, auditorW.PrivateKey, 1765000000); err != nil {
		t.Fatalf("SignAuditAttestation: %v", err)
	}
	manPath := filepath.Join(keyDir, DefaultCeremonyManifestFile)
	if err := WriteCeremonyManifest(manPath, manifest); err != nil {
		t.Fatalf("WriteCeremonyManifest: %v", err)
	}
	loaded, err := LoadCeremonyManifest(manPath)
	if err != nil {
		t.Fatalf("LoadCeremonyManifest: %v", err)
	}
	opts := CeremonyVerifyOptions{
		ExpectedBundleVKSHA3: bundleHex,
		TrustedAuditPubKeys:  []string{audPubHex},
		RequireAudit:         true,
	}
	if err := VerifyCeremonyManifest(loaded, keyDir, opts); err != nil {
		t.Fatalf("VerifyCeremonyManifest failed on valid signed manifest: %v", err)
	}

	tampered := *loaded
	tampered.AuditAttestations = append([]AuditAttestation(nil), loaded.AuditAttestations...)
	tampered.AuditAttestations[0].ReportSHA3 = strings.Repeat("a", 64)
	if err := VerifyCeremonyManifest(&tampered, keyDir, opts); err == nil {
		t.Fatal("expected tampered report_sha3 to fail ML-DSA-65 verification")
	}

	otherW, _ := crypto.NewWallet()
	if err := VerifyCeremonyManifest(loaded, keyDir, CeremonyVerifyOptions{
		TrustedAuditPubKeys: []string{hex.EncodeToString(otherW.PublicKey)},
		RequireAudit:        true,
	}); err == nil {
		t.Fatal("expected untrusted auditor pubkey to be rejected")
	}

	if err := os.WriteFile(filepath.Join(keyDir, shieldVKFile), []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyCeremonyManifest(loaded, keyDir, opts); err == nil {
		t.Fatal("expected corrupted on-disk VK to fail VerifyCeremonyManifest")
	}
}
