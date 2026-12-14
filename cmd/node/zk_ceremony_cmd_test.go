package main

import (
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/consensys/gnark/backend/groth16"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/zk"
	"github.com/spf13/cobra"
)

func execZKCobraCmd(t *testing.T, cmd *cobra.Command, args ...string) {
	t.Helper()
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("command %s %v failed: %v", cmd.Name(), args, err)
	}
}

func TestCLIZKAuditAndMPCCeremonyFlow(t *testing.T) {
	tmp := t.TempDir()

	// 1. Run `zk audit --json --out <audit.json>`.
	auditPath := filepath.Join(tmp, "audit.json")
	execZKCobraCmd(t, newZKAuditCmd(), "--json", "--out", auditPath)
	rawAudit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit output: %v", err)
	}
	var report zk.CircuitAuditReport
	if err := json.Unmarshal(rawAudit, &report); err != nil {
		t.Fatalf("unmarshal CircuitAuditReport: %v", err)
	}
	if !report.AllPassed || !report.ExternalAuditRequired || len(report.Circuits) != 4 {
		t.Fatalf("unexpected CLI audit report: %+v", report)
	}

	// 2. Exercise CLI `zk mpc` Phase 1 commands at lightweight domainN=16 for fast CI cadence
	//    (full 2-party N=4096 CircuitShield Phase 1+2 proof generation runs in internal/zk).
	p1Init := filepath.Join(tmp, "p1_0.mpc")
	p1Step1 := filepath.Join(tmp, "p1_1.mpc")
	p1Step2 := filepath.Join(tmp, "p1_2.mpc")
	commonsPath := filepath.Join(tmp, "commons.srs")
	p1JSON := filepath.Join(tmp, "phase1.json")
	beaconHex := hex.EncodeToString([]byte("onx-cli-ceremony-beacon-challenge-32bytes"))

	execZKCobraCmd(t, newZKMPCCmd(), "init-phase1", "--domain-n", "16", "--out", p1Init)
	execZKCobraCmd(t, newZKMPCCmd(), "contribute-phase1", "--in", p1Init, "--out", p1Step1)
	execZKCobraCmd(t, newZKMPCCmd(), "contribute-phase1", "--in", p1Step1, "--out", p1Step2)
	execZKCobraCmd(t, newZKMPCCmd(), "finalize-phase1",
		"--domain-n", "16", "--beacon-hex", beaconHex,
		"--contrib", p1Step1, "--contrib", p1Step2,
		"--out", commonsPath, "--summary", p1JSON,
	)

	// Confirm init-phase2 cleanly rejects an undersized Phase 1 commons via CLI.
	initP2Cmd := newZKMPCCmd()
	initP2Cmd.SetArgs([]string{"init-phase2", "--circuit", zk.CircuitShield, "--commons", commonsPath, "--out", filepath.Join(tmp, "shield_0.mpc")})
	if err := initP2Cmd.Execute(); err == nil {
		t.Fatal("expected init-phase2 to reject undersized N=16 commons")
	}

	// 3. Populate shielded VKs & R1CS-bound Phase2 summaries and exercise build-manifest / attest-audit / verify-ceremony CLI.
	keyDir := filepath.Join(tmp, "keys")
	if err := os.MkdirAll(keyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	devKeys, err := zk.SetupDevShieldedKeys()
	if err != nil {
		t.Fatal(err)
	}
	saveDevSingleVK := func(name string, vk groth16.VerifyingKey, summaryOut string) {
		rawVK, err := zk.MarshalVerifyingKey(vk)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keyDir, name+".vk"), rawVK, 0o600); err != nil {
			t.Fatal(err)
		}
		vSum := sha3.Sum256(rawVK)
		p1Bytes, _ := os.ReadFile(p1JSON)
		var p1 zk.Phase1Summary
		_ = json.Unmarshal(p1Bytes, &p1)
		_, csys, err := zk.CompileNamedCircuit(name)
		if err != nil {
			t.Fatal(err)
		}
		rSum, _ := zk.R1CSDigest(csys)
		b, _ := json.Marshal(zk.Phase2Summary{
			Circuit:        name,
			R1CSDigestSHA3: hex.EncodeToString(rSum[:]),
			CommonsSHA3:    p1.CommonsFileSHA3,
			BeaconSHA3:     p1.BeaconSHA3,
			VKSHA3:         hex.EncodeToString(vSum[:]),
			Contributors:   p1.Contributors,
		})
		if err := os.WriteFile(summaryOut, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p2ShieldJSON := filepath.Join(tmp, "phase2_shield.json")
	p2UnshieldJSON := filepath.Join(tmp, "phase2_unshield.json")
	p2TransferJSON := filepath.Join(tmp, "phase2_transfer.json")
	saveDevSingleVK(zk.CircuitShield, devKeys.VK.Shield, p2ShieldJSON)
	saveDevSingleVK(zk.CircuitUnshield, devKeys.VK.Unshield, p2UnshieldJSON)
	saveDevSingleVK(zk.CircuitShieldedTransfer, devKeys.VK.Transfer, p2TransferJSON)

	// 3. Build manifest, attest external auditor ML-DSA-65 signature, and verify via CLI.
	manPath := filepath.Join(keyDir, zk.DefaultCeremonyManifestFile)
	execZKCobraCmd(t, newZKMPCCmd(), "build-manifest",
		"--chain-id", "1", "--network", "testnet",
		"--phase1", p1JSON,
		"--phase2", p2ShieldJSON, "--phase2", p2UnshieldJSON, "--phase2", p2TransferJSON,
		"--key-dir", keyDir, "--out", manPath,
	)

	auditorW, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	privKeyFile := filepath.Join(tmp, "auditor.key")
	if err := os.WriteFile(privKeyFile, []byte(hex.EncodeToString(auditorW.PrivateKey)), 0o600); err != nil {
		t.Fatal(err)
	}
	repSum := sha3.Sum256([]byte("cli-audit-report-body"))
	audPubHex := hex.EncodeToString(auditorW.PublicKey)
	execZKCobraCmd(t, newZKMPCCmd(), "attest-audit",
		"--manifest", manPath, "--auditor", "CLIAuditFirm",
		"--report-sha3", hex.EncodeToString(repSum[:]),
		"--pubkey-hex", audPubHex, "--privkey-file", privKeyFile,
	)

	vks, err := zk.LoadShieldedVerifyingKeys(keyDir, "")
	if err != nil {
		t.Fatal(err)
	}
	bundleHex, _ := vks.DigestHex()
	_ = core.ChainID
	execZKCobraCmd(t, newZKMPCCmd(), "verify-ceremony",
		"--dir", keyDir, "--manifest", manPath, "--sha3", bundleHex,
		"--audit-pubkeys", audPubHex, "--require-audit",
	)
}
