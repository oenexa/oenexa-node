package node

import (
	"crypto/sha3"
	"encoding/hex"
	"path/filepath"
	"testing"

	"github.com/consensys/gnark/backend/groth16"
	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/zk"
)

func buildSignedManifestForDir(t *testing.T, keyDir string, vks *zk.ShieldedVerifyingKeys, contribs int) (*zk.CeremonyManifest, string) {
	t.Helper()
	commonsHex := hex.EncodeToString(make([]byte, 32))
	beaconHex := hex.EncodeToString(make([]byte, 32))
	steps := make([]zk.MPCStepRecord, contribs)
	for i := range steps {
		steps[i] = zk.MPCStepRecord{Index: i + 1, FileSHA3: commonsHex, ChallengeHex: beaconHex}
	}
	p1 := &zk.Phase1Summary{
		DomainN:          8192,
		BeaconSHA3:       beaconHex,
		CommonsFileSHA3:  commonsHex,
		CommonsDomainLen: 8192,
		Contributors:     steps,
	}
	vkMap := map[string]groth16.VerifyingKey{
		zk.CircuitShield:           vks.Shield,
		zk.CircuitUnshield:         vks.Unshield,
		zk.CircuitShieldedTransfer: vks.Transfer,
	}
	var p2s []zk.Phase2Summary
	for _, circuit := range []string{zk.CircuitShield, zk.CircuitUnshield, zk.CircuitShieldedTransfer} {
		_, csys, err := zk.CompileNamedCircuit(circuit)
		if err != nil {
			t.Fatal(err)
		}
		rSum, err := zk.R1CSDigest(csys)
		if err != nil {
			t.Fatal(err)
		}
		rawVK, err := zk.MarshalVerifyingKey(vkMap[circuit])
		if err != nil {
			t.Fatal(err)
		}
		vSum := sha3.Sum256(rawVK)
		p2s = append(p2s, zk.Phase2Summary{
			Circuit:        circuit,
			R1CSDigestSHA3: hex.EncodeToString(rSum[:]),
			CommonsSHA3:    commonsHex,
			BeaconSHA3:     beaconHex,
			VKSHA3:         hex.EncodeToString(vSum[:]),
			Contributors:   steps,
		})
	}
	m, err := zk.BuildCeremonyManifest(core.ChainID, "testnet", p1, p2s, keyDir)
	if err != nil {
		t.Fatalf("BuildCeremonyManifest: %v", err)
	}
	auditorW, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	repSum := sha3.Sum256([]byte("third-party-audit-report-sha3"))
	if err := zk.SignAuditAttestation(m, "IndependentAuditOrg", hex.EncodeToString(repSum[:]), "https://audit.example/onx", auditorW.PublicKey, auditorW.PrivateKey, 1765100000); err != nil {
		t.Fatalf("SignAuditAttestation: %v", err)
	}
	return m, hex.EncodeToString(auditorW.PublicKey)
}

func TestNodeInitZK_AuditManifestGate(t *testing.T) {
	tmp := t.TempDir()
	vkDir := filepath.Join(tmp, "zk-keys")
	keys, err := zk.SetupDevShieldedKeys()
	if err != nil {
		t.Fatalf("SetupDevShieldedKeys: %v", err)
	}
	if err := keys.VK.SaveDir(vkDir); err != nil {
		t.Fatalf("SaveDir: %v", err)
	}
	bundleHex, err := keys.VK.DigestHex()
	if err != nil {
		t.Fatalf("DigestHex: %v", err)
	}

	// 1. Default config remains disabled (fail-closed).
	defCfg := config.Default()
	defCfg.Node.DataDir = tmp
	nOff := &Node{cfg: defCfg, st: state.NewStateDB()}
	if err := nOff.initZK(); err != nil {
		t.Fatalf("disabled initZK: %v", err)
	}
	if nOff.st.ShieldedVerifier() != nil {
		t.Fatal("expected nil ShieldedVerifier when zk.enabled=false")
	}

	// 2. RequireAuditManifest=true without manifest must fail closed.
	cfgNoManifest := config.Default()
	cfgNoManifest.Node.DataDir = tmp
	cfgNoManifest.ZK = config.ZKConfig{
		Enabled:              true,
		VerifyingKeyDir:      vkDir,
		VerifyingKeySHA3:     bundleHex,
		RequireAuditManifest: true,
	}
	if err := (&Node{cfg: cfgNoManifest, st: state.NewStateDB()}).initZK(); err == nil {
		t.Fatal("expected initZK to fail closed when audit manifest is missing")
	}

	// 3. Valid ceremony manifest + trusted ML-DSA-65 auditor signature attaches verifier.
	manifest, audPubHex := buildSignedManifestForDir(t, vkDir, keys.VK, zk.MinMPCContributors)
	manPath := filepath.Join(vkDir, zk.DefaultCeremonyManifestFile)
	if err := zk.WriteCeremonyManifest(manPath, manifest); err != nil {
		t.Fatal(err)
	}
	cfgValid := cfgNoManifest
	cfgValid.ZK.TrustedAuditPubKeys = []string{audPubHex}
	nValid := &Node{cfg: cfgValid, st: state.NewStateDB()}
	if err := nValid.initZK(); err != nil {
		t.Fatalf("expected valid signed manifest initZK to succeed, got: %v", err)
	}
	if nValid.st.ShieldedVerifier() == nil {
		t.Fatal("expected active ShieldedVerifier after valid audit gate")
	}

	// 4. Empty TrustedAuditPubKeys or wrong pubkey fails closed.
	cfgBadKey := cfgValid
	otherW, _ := crypto.NewWallet()
	cfgBadKey.ZK.TrustedAuditPubKeys = []string{hex.EncodeToString(otherW.PublicKey)}
	if err := (&Node{cfg: cfgBadKey, st: state.NewStateDB()}).initZK(); err == nil {
		t.Fatal("expected initZK to reject untrusted auditor pubkey")
	}

	// 5. Single-contributor manifest fails RequireAuditManifest (>= 2 MPC contributors enforced).
	singleManifest, singlePub := buildSignedManifestForDir(t, vkDir, keys.VK, 1)
	singlePath := filepath.Join(tmp, "single_manifest.json")
	if err := zk.WriteCeremonyManifest(singlePath, singleManifest); err != nil {
		t.Fatal(err)
	}
	cfgSingle := cfgValid
	cfgSingle.ZK.AuditManifestPath = singlePath
	cfgSingle.ZK.TrustedAuditPubKeys = []string{singlePub}
	if err := (&Node{cfg: cfgSingle, st: state.NewStateDB()}).initZK(); err == nil {
		t.Fatal("expected single-contributor manifest to fail RequireAuditManifest")
	}
}
