package zk

import (
	"bytes"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/constraint"
	bn254cs "github.com/consensys/gnark/constraint/bn254"
	"github.com/consensys/gnark/frontend"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// Circuit identifier constants and audit report status markers.
const (
	CircuitShield           = "shield"
	CircuitUnshield         = "unshield"
	CircuitShieldedTransfer = "transfer"
	CircuitRollupTxStep     = "rollup_tx"

	CircuitAuditReportSchema  = "ONX-ZK-AUDIT-REPORT-V1"
	CircuitAuditStatusPending = "INTERNAL_R1CS_VERIFIED_PENDING_EXTERNAL_AUDIT"
)

// SoundnessProbeResult records a single deterministic R1CS constraint-solver test
// verifying that valid witnesses pass and adversarial mutations are rejected.
type SoundnessProbeResult struct {
	Probe             string `json:"probe"`
	ExpectedSatisfied bool   `json:"expected_satisfied"`
	ObservedSatisfied bool   `json:"observed_satisfied"`
	Passed            bool   `json:"passed"`
}

// CircuitAuditEntry describes one compiled R1CS circuit for external auditor review.
type CircuitAuditEntry struct {
	Name                    string                 `json:"name"`
	DomainTags              []uint64               `json:"domain_tags"`
	Constraints             int                    `json:"constraints"`
	PublicVariables         int                    `json:"public_variables"`
	SecretVariables         int                    `json:"secret_variables"`
	InternalVariables       int                    `json:"internal_variables"`
	RequiredPhase1DomainN   uint64                 `json:"required_phase1_domain_n"`
	R1CSDigestSHA3          string                 `json:"r1cs_digest_sha3"`
	UnconstrainedWiresCheck string                 `json:"unconstrained_wires_check"`
	SoundnessProbes         []SoundnessProbeResult `json:"soundness_probes"`
	AllProbesPassed         bool                   `json:"all_probes_passed"`
}

// CircuitAuditReport summarizes automated R1CS invariants across all ONX circuits.
// External human cryptographic sign-off remains mandatory before production [zk].enabled = true.
type CircuitAuditReport struct {
	SchemaVersion            string              `json:"schema_version"`
	AuditStatus              string              `json:"audit_status"`
	ExternalAuditRequired    bool                `json:"external_audit_required"`
	MaxConstraints           int                 `json:"max_constraints"`
	RecommendedPhase1DomainN uint64              `json:"recommended_phase1_domain_n"`
	Circuits                 []CircuitAuditEntry `json:"circuits"`
	AllPassed                bool                `json:"all_passed"`
	ReportDigestSHA3         string              `json:"report_digest_sha3"`
}

// AllCircuitNames returns the canonical ordered set of ONX ZK circuits.
func AllCircuitNames() []string {
	return []string{CircuitShield, CircuitUnshield, CircuitShieldedTransfer, CircuitRollupTxStep}
}

// NextPowerOfTwo returns the smallest power of two >= max(4, n) for gnark Phase 1 SRS domains.
func NextPowerOfTwo(n int) uint64 {
	if n < 4 {
		n = 4
	}
	return ecc.NextPowerOfTwo(uint64(n))
}

// R1CSDigest computes a domain-separated SHA-3-256 digest of a compiled R1CS.
func R1CSDigest(csys constraint.ConstraintSystem) ([32]byte, error) {
	var out [32]byte
	if csys == nil {
		return out, errors.New("zk audit: nil constraint system")
	}
	var buf bytes.Buffer
	if _, err := csys.WriteTo(&buf); err != nil {
		return out, fmt.Errorf("zk audit: serialize r1cs: %w", err)
	}
	h := sha3.New256()
	_, _ = h.Write([]byte("OENEXA-ZK-R1CS-V1:"))
	_, _ = h.Write(buf.Bytes())
	copy(out[:], h.Sum(nil))
	return out, nil
}

// CompileNamedCircuit compiles the requested ONX circuit using the exact production R1CS configuration.
func CompileNamedCircuit(name string) (*bn254cs.R1CS, constraint.ConstraintSystem, error) {
	var csys constraint.ConstraintSystem
	switch name {
	case CircuitShield, CircuitUnshield, CircuitShieldedTransfer:
		scs, err := CompileShieldedCS()
		if err != nil {
			return nil, nil, err
		}
		switch name {
		case CircuitShield:
			csys = scs.Shield
		case CircuitUnshield:
			csys = scs.Unshield
		default:
			csys = scs.Transfer
		}
	case CircuitRollupTxStep:
		var err error
		csys, err = CompileRollupCS()
		if err != nil {
			return nil, nil, err
		}
	default:
		return nil, nil, fmt.Errorf("zk audit: unknown circuit %q", name)
	}
	typed, ok := csys.(*bn254cs.R1CS)
	if !ok {
		return nil, nil, fmt.Errorf("zk audit: circuit %q has unexpected R1CS type %T", name, csys)
	}
	return typed, csys, nil
}

// AuditAllCircuits compiles all four ONX BN254 Groth16 circuits, extracts canonical
// R1CS fingerprints, runs soundness probes, and builds a machine-verifiable dossier.
func AuditAllCircuits() (*CircuitAuditReport, error) {
	scs, err := CompileShieldedCS()
	if err != nil {
		return nil, err
	}
	rollupCS, err := CompileRollupCS()
	if err != nil {
		return nil, err
	}
	specs := []struct {
		name string
		csys constraint.ConstraintSystem
		tags []uint64
	}{
		{CircuitShield, scs.Shield, []uint64{TagShieldCM, TagShieldBind}},
		{CircuitUnshield, scs.Unshield, []uint64{TagOwner, TagShieldCM, TagNullifier, TagUnshieldBind}},
		{CircuitShieldedTransfer, scs.Transfer, []uint64{TagOwner, TagShieldCM, TagNullifier, TagTransferBind}},
		{CircuitRollupTxStep, rollupCS, []uint64{TagL2Leaf, TagL2Tx, TagL2Merkle}},
	}
	report := &CircuitAuditReport{
		SchemaVersion:         CircuitAuditReportSchema,
		AuditStatus:           CircuitAuditStatusPending,
		ExternalAuditRequired: true,
		AllPassed:             true,
	}
	for _, s := range specs {
		digest, err := R1CSDigest(s.csys)
		if err != nil {
			return nil, err
		}
		nbC := s.csys.GetNbConstraints()
		if nbC > report.MaxConstraints {
			report.MaxConstraints = nbC
		}
		wireNote := "clean"
		if err := s.csys.CheckUnconstrainedWires(); err != nil {
			wireNote = err.Error()
		}
		probes, err := VerifyCircuitSoundness(s.name, s.csys)
		if err != nil {
			return nil, err
		}
		allOK := true
		for _, p := range probes {
			if !p.Passed {
				allOK = false
			}
		}
		if !allOK {
			report.AllPassed = false
		}
		report.Circuits = append(report.Circuits, CircuitAuditEntry{
			Name:                    s.name,
			DomainTags:              s.tags,
			Constraints:             nbC,
			PublicVariables:         s.csys.GetNbPublicVariables(),
			SecretVariables:         s.csys.GetNbSecretVariables(),
			InternalVariables:       s.csys.GetNbInternalVariables(),
			RequiredPhase1DomainN:   NextPowerOfTwo(nbC),
			R1CSDigestSHA3:          hex.EncodeToString(digest[:]),
			UnconstrainedWiresCheck: wireNote,
			SoundnessProbes:         probes,
			AllProbesPassed:         allOK,
		})
	}
	report.RecommendedPhase1DomainN = NextPowerOfTwo(report.MaxConstraints)
	raw, err := json.Marshal(report)
	if err != nil {
		return nil, err
	}
	sum := sha3.Sum256(append([]byte("OENEXA-ZK-AUDIT-REPORT-V1:"), raw...))
	report.ReportDigestSHA3 = hex.EncodeToString(sum[:])
	return report, nil
}

// VerifyCircuitSoundness executes deterministic completeness and adversarial forgery probes
// directly against a compiled R1CS solver.
func VerifyCircuitSoundness(name string, csys constraint.ConstraintSystem) ([]SoundnessProbeResult, error) {
	if csys == nil {
		return nil, fmt.Errorf("zk audit: nil constraint system for %s", name)
	}
	switch name {
	case CircuitShield:
		return probeShieldSoundness(csys)
	case CircuitUnshield:
		return probeUnshieldSoundness(csys)
	case CircuitShieldedTransfer:
		return probeTransferSoundness(csys)
	case CircuitRollupTxStep:
		return probeRollupSoundness(csys)
	default:
		return nil, fmt.Errorf("zk audit: unknown circuit %q", name)
	}
}

func runProbe(csys constraint.ConstraintSystem, name string, assign frontend.Circuit, want bool) SoundnessProbeResult {
	w, err := frontend.NewWitness(assign, ecc.BN254.ScalarField())
	got := false
	if err == nil {
		_, sErr := csys.Solve(w)
		got = sErr == nil
	}
	return SoundnessProbeResult{Probe: name, ExpectedSatisfied: want, ObservedSatisfied: got, Passed: got == want}
}

func probeShieldSoundness(csys constraint.ConstraintSystem) ([]SoundnessProbeResult, error) {
	ownerHash := big.NewInt(1111)
	rho, rcm := big.NewInt(2222), big.NewInt(3333)
	amt := uint64(500)
	cm, err := ComputeShieldedNoteCommitment(amt, ownerHash, rho, rcm)
	if err != nil {
		return nil, err
	}
	cmFr, _ := Bytes32ToCanonicalFr(cm)
	sender := [crypto.AddressSize]byte{0x0a, 0x0b}
	sHi, sLo := AddressTo128Limbs(sender)
	amtBI, chainBI := new(big.Int).SetUint64(amt), new(big.Int).SetUint64(core.ChainID)
	bind, err := HashFields(TagShieldBind, cmFr, amtBI, sHi, sLo, chainBI)
	if err != nil {
		return nil, err
	}
	valid := &ShieldCircuit{OwnerHash: ownerHash, Rho: rho, Rcm: rcm, Commitment: cmFr, Amount: amtBI, SenderHi: sHi, SenderLo: sLo, ChainID: chainBI, BindDigest: bind}
	forgedAmt := *valid
	forgedAmt.Amount = new(big.Int).SetUint64(amt + 1)
	forgedBind := *valid
	forgedBind.ChainID = new(big.Int).SetUint64(core.ChainID + 1)
	return []SoundnessProbeResult{
		runProbe(csys, "valid_shield_witness", valid, true),
		runProbe(csys, "reject_forged_amount_commitment", &forgedAmt, false),
		runProbe(csys, "reject_unbound_chain_id", &forgedBind, false),
	}, nil
}

func probeUnshieldSoundness(csys constraint.ConstraintSystem) ([]SoundnessProbeResult, error) {
	sk, rho, rcm := big.NewInt(4444), big.NewInt(5555), big.NewInt(6666)
	ownerHash, err := OwnerHashFromSpendingKey(sk)
	if err != nil {
		return nil, err
	}
	amt := uint64(750)
	cm, err := ComputeShieldedNoteCommitment(amt, ownerHash, rho, rcm)
	if err != nil {
		return nil, err
	}
	nf, err := ComputeShieldedNullifier(sk, rho, cm)
	if err != nil {
		return nil, err
	}
	cmFr, _ := Bytes32ToCanonicalFr(cm)
	nfFr, _ := Bytes32ToCanonicalFr(nf)
	rHi, rLo := Bytes32To128Limbs([32]byte{0x11})
	recHi, recLo := AddressTo128Limbs([crypto.AddressSize]byte{0x22})
	amtBI, chainBI := new(big.Int).SetUint64(amt), new(big.Int).SetUint64(core.ChainID)
	bind, err := HashFields(TagUnshieldBind, cmFr, nfFr, amtBI, rHi, rLo, recHi, recLo, chainBI)
	if err != nil {
		return nil, err
	}
	valid := &UnshieldCircuit{SpendingKey: sk, Rho: rho, Rcm: rcm, Commitment: cmFr, Nullifier: nfFr, Amount: amtBI, RootHi: rHi, RootLo: rLo, RecipientHi: recHi, RecipientLo: recLo, ChainID: chainBI, BindDigest: bind}
	wrongSK := *valid
	wrongSK.SpendingKey = big.NewInt(4445)
	forgedAmt := *valid
	forgedAmt.Amount = new(big.Int).SetUint64(amt + 10)
	return []SoundnessProbeResult{
		runProbe(csys, "valid_unshield_witness", valid, true),
		runProbe(csys, "reject_wrong_spending_key", &wrongSK, false),
		runProbe(csys, "reject_forged_withdrawal_amount", &forgedAmt, false),
	}, nil
}

func probeTransferSoundness(csys constraint.ConstraintSystem) ([]SoundnessProbeResult, error) {
	sk, inRho, inRcm := big.NewInt(7777), big.NewInt(8888), big.NewInt(9999)
	outOwner, outRho, outRcm := big.NewInt(1234), big.NewInt(2345), big.NewInt(3456)
	ownerHash, err := OwnerHashFromSpendingKey(sk)
	if err != nil {
		return nil, err
	}
	val := uint64(900)
	inCm, err := ComputeShieldedNoteCommitment(val, ownerHash, inRho, inRcm)
	if err != nil {
		return nil, err
	}
	nf, err := ComputeShieldedNullifier(sk, inRho, inCm)
	if err != nil {
		return nil, err
	}
	outCm, err := ComputeShieldedNoteCommitment(val, outOwner, outRho, outRcm)
	if err != nil {
		return nil, err
	}
	inflatedCm, err := ComputeShieldedNoteCommitment(val+1, outOwner, outRho, outRcm)
	if err != nil {
		return nil, err
	}
	inCmFr, _ := Bytes32ToCanonicalFr(inCm)
	nfFr, _ := Bytes32ToCanonicalFr(nf)
	outCmFr, _ := Bytes32ToCanonicalFr(outCm)
	infCmFr, _ := Bytes32ToCanonicalFr(inflatedCm)
	rHi, rLo := Bytes32To128Limbs([32]byte{0x33})
	chainBI := new(big.Int).SetUint64(core.ChainID)
	bind, err := HashFields(TagTransferBind, inCmFr, nfFr, outCmFr, rHi, rLo, chainBI)
	if err != nil {
		return nil, err
	}
	infBind, err := HashFields(TagTransferBind, inCmFr, nfFr, infCmFr, rHi, rLo, chainBI)
	if err != nil {
		return nil, err
	}
	valid := &ShieldedTransferCircuit{SpendingKey: sk, InValue: new(big.Int).SetUint64(val), InRho: inRho, InRcm: inRcm, OutOwnerHash: outOwner, OutRho: outRho, OutRcm: outRcm, InCommitment: inCmFr, Nullifier: nfFr, OutCommitment: outCmFr, RootHi: rHi, RootLo: rLo, ChainID: chainBI, BindDigest: bind}
	inflated := *valid
	inflated.OutCommitment = infCmFr
	inflated.BindDigest = infBind
	wrongSK := *valid
	wrongSK.SpendingKey = big.NewInt(7778)
	return []SoundnessProbeResult{
		runProbe(csys, "valid_value_conserving_transfer", valid, true),
		runProbe(csys, "reject_value_inflation", &inflated, false),
		runProbe(csys, "reject_forged_nullifier_key", &wrongSK, false),
	}, nil
}

func probeRollupSoundness(csys constraint.ConstraintSystem) ([]SoundnessProbeResult, error) {
	from := [crypto.AddressSize]byte{0x01}
	to := [crypto.AddressSize]byte{0x02}
	col := [crypto.AddressSize]byte{0x03}
	tree := NewZKStateTree()
	if err := tree.SetAccount(from, 0, 5000); err != nil {
		return nil, err
	}
	tx := &core.Transaction{Version: core.ProtocolVersion, ChainID: core.ChainID, Type: core.TxTransfer, Nonce: 0, From: from, To: to, Amount: 1000, GasLimit: 10, GasPrice: 5}
	_, _, _, valid, err := buildRollupStepAssignment(tree, tx, col)
	if err != nil {
		return nil, err
	}
	badNonce := *valid
	badNonce.TxNonce = big.NewInt(1)
	badPostRoot := *valid
	badPostRoot.PostRoot = valid.PreRoot
	return []SoundnessProbeResult{
		runProbe(csys, "valid_l2_transfer_step", valid, true),
		runProbe(csys, "reject_nonce_replay_mutation", &badNonce, false),
		runProbe(csys, "reject_forged_post_root", &badPostRoot, false),
	}, nil
}
