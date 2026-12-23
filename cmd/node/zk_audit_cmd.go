package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/zk"
	"github.com/spf13/cobra"
)

func newZKAuditCmd() *cobra.Command {
	var jsonOut bool
	var outPath string
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Compile ONX R1CS circuits, compute canonical digests, and run soundness probes",
		RunE: func(_ *cobra.Command, _ []string) error {
			report, err := zk.AuditAllCircuits()
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(report, "", "  ")
			if err != nil {
				return err
			}
			if strings.TrimSpace(outPath) != "" {
				if err := writeBoundedJSONFile(outPath, raw); err != nil {
					return err
				}
			}
			if jsonOut {
				fmt.Println(string(raw))
			} else {
				fmt.Printf("ONX R1CS Circuit Audit Dossier (%s)\n", report.SchemaVersion)
				fmt.Printf("  status            : %s\n", report.AuditStatus)
				fmt.Printf("  max_constraints   : %d (recommended Phase 1 domain N=%d)\n", report.MaxConstraints, report.RecommendedPhase1DomainN)
				fmt.Printf("  report_sha3       : %s\n", report.ReportDigestSHA3)
				for _, c := range report.Circuits {
					fmt.Printf("  - %-9s constraints=%-6d pub=%-2d sec=%-3d int=%-5d N=%-6d probes=%d pass=%v r1cs_sha3=%s\n",
						c.Name, c.Constraints, c.PublicVariables, c.SecretVariables, c.InternalVariables,
						c.RequiredPhase1DomainN, len(c.SoundnessProbes), c.AllProbesPassed, c.R1CSDigestSHA3[:16])
				}
			}
			if !report.AllPassed {
				return errors.New("one or more automated R1CS soundness probes failed")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "output machine-readable JSON audit dossier")
	cmd.Flags().StringVar(&outPath, "out", "", "optional file path to write the JSON audit dossier")
	return cmd
}

func newZKMPCAttestAuditCmd() *cobra.Command {
	var manPath, outPath, auditor, reportSHA3, reportURL, pubHex, privFile string
	cmd := &cobra.Command{
		Use:   "attest-audit",
		Short: "Attach an ML-DSA-65 external cryptographic audit signature to a ceremony manifest",
		RunE: func(_ *cobra.Command, _ []string) error {
			if strings.TrimSpace(manPath) == "" {
				return errors.New("--manifest is required")
			}
			m, err := zk.LoadCeremonyManifest(manPath)
			if err != nil {
				return err
			}
			pubRaw, err := decodeStrictHex(pubHex, crypto.PublicKeySize, "pubkey-hex")
			if err != nil {
				return err
			}
			privHex := strings.TrimSpace(os.Getenv("ONX_AUDIT_PRIVKEY_HEX"))
			if strings.TrimSpace(privFile) != "" {
				b, err := readSmallTextFile(privFile, 16*1024)
				if err != nil {
					return err
				}
				privHex = strings.TrimSpace(string(b))
			}
			if privHex == "" {
				return errors.New("either --privkey-file or ONX_AUDIT_PRIVKEY_HEX is required")
			}
			privRaw, err := decodeStrictHex(privHex, crypto.PrivateKeySize, "auditor privkey")
			if err != nil {
				return err
			}
			if err := zk.SignAuditAttestation(m, auditor, reportSHA3, reportURL, pubRaw, privRaw, 0); err != nil {
				return err
			}
			target := manPath
			if strings.TrimSpace(outPath) != "" {
				target = outPath
			}
			if err := zk.WriteCeremonyManifest(target, m); err != nil {
				return err
			}
			fmt.Printf("Audit attestation recorded in %s (auditor=%s, total_attestations=%d)\n", target, auditor, len(m.AuditAttestations))
			return nil
		},
	}
	cmd.Flags().StringVar(&manPath, "manifest", "", "input ceremony_manifest.json path")
	cmd.Flags().StringVar(&outPath, "out", "", "output manifest path (defaults to --manifest in place)")
	cmd.Flags().StringVar(&auditor, "auditor", "", "independent audit organization name")
	cmd.Flags().StringVar(&reportSHA3, "report-sha3", "", "64-char SHA-3-256 hex digest of the published audit report")
	cmd.Flags().StringVar(&reportURL, "report-url", "", "optional canonical URL of the signed audit report")
	cmd.Flags().StringVar(&pubHex, "pubkey-hex", "", "hex-encoded ML-DSA-65 public key of the auditor")
	cmd.Flags().StringVar(&privFile, "privkey-file", "", "path to file containing hex-encoded ML-DSA-65 private key (or set ONX_AUDIT_PRIVKEY_HEX)")
	return cmd
}

func newZKMPCVerifyCeremonyCmd() *cobra.Command {
	var dir, manPath, bundleSHA3 string
	var pubKeys []string
	var requireAudit, verifyRollup bool
	cmd := &cobra.Command{
		Use:   "verify-ceremony",
		Short: "Verify R1CS digests, MPC summaries, VerifyingKeys, and optional audit attestations",
		RunE: func(_ *cobra.Command, _ []string) error {
			if strings.TrimSpace(dir) == "" {
				return errors.New("--dir is required")
			}
			targetMan := filepath.Join(dir, zk.DefaultCeremonyManifestFile)
			if strings.TrimSpace(manPath) != "" {
				targetMan = manPath
			}
			m, err := zk.LoadCeremonyManifest(targetMan)
			if err != nil {
				return err
			}
			opts := zk.CeremonyVerifyOptions{
				ExpectedBundleVKSHA3: bundleSHA3,
				TrustedAuditPubKeys:  pubKeys,
				RequireAudit:         requireAudit,
				VerifyRollupVK:       verifyRollup,
			}
			if err := zk.VerifyCeremonyManifest(m, dir, opts); err != nil {
				return err
			}
			fmt.Printf("OK: ceremony manifest verified (bundle_sha3=%s, phase1_contribs=%d, attestations=%d, audit_checked=%v)\n",
				m.ShieldedBundleVKSHA3, len(m.Phase1.Contributors), len(m.AuditAttestations), requireAudit || len(pubKeys) > 0)
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "directory containing shield.vk, unshield.vk, transfer.vk")
	cmd.Flags().StringVar(&manPath, "manifest", "", "ceremony_manifest.json path (defaults to <dir>/ceremony_manifest.json)")
	cmd.Flags().StringVar(&bundleSHA3, "sha3", "", "optional expected 64-char shielded VK bundle SHA-3-256 hex")
	cmd.Flags().StringSliceVar(&pubKeys, "audit-pubkeys", nil, "comma-separated hex ML-DSA-65 trusted auditor public keys")
	cmd.Flags().BoolVar(&requireAudit, "require-audit", false, "require >=2 MPC contributors and trusted ML-DSA-65 audit sign-off")
	cmd.Flags().BoolVar(&verifyRollup, "verify-rollup", false, "also require and verify rollup_tx.vk against the manifest")
	return cmd
}

func decodeStrictHex(input string, wantLen int, label string) ([]byte, error) {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(input), "0x"), "0X")
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) != wantLen {
		return nil, fmt.Errorf("%s must be %d hex-encoded bytes", label, wantLen)
	}
	return raw, nil
}
