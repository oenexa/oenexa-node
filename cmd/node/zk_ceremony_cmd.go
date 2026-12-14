package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/zk"
	"github.com/spf13/cobra"
)

func newZKMPCCmd() *cobra.Command {
	mpcCmd := &cobra.Command{
		Use:   "mpc",
		Short: "Run and verify multi-party Groth16 Powers-of-Tau and circuit Phase 2 ceremonies",
	}
	mpcCmd.AddCommand(
		newZKMPCInitPhase1Cmd(),
		newZKMPCContributePhase1Cmd(),
		newZKMPCFinalizePhase1Cmd(),
		newZKMPCInitPhase2Cmd(),
		newZKMPCContributePhase2Cmd(),
		newZKMPCFinalizePhase2Cmd(),
		newZKMPCBuildManifestCmd(),
		newZKMPCAttestAuditCmd(),
		newZKMPCVerifyCeremonyCmd(),
	)
	return mpcCmd
}

func newZKMPCInitPhase1Cmd() *cobra.Command {
	var domainN uint64
	var outPath string
	cmd := &cobra.Command{
		Use:   "init-phase1",
		Short: "Initialize an empty Phase 1 Powers-of-Tau transcript file",
		RunE: func(_ *cobra.Command, _ []string) error {
			sha, err := zk.InitPhase1(domainN, outPath)
			if err != nil {
				return err
			}
			fmt.Printf("Phase 1 initialized (N=%d, path=%s, sha3=%s)\n", domainN, outPath, sha)
			return nil
		},
	}
	cmd.Flags().Uint64Var(&domainN, "domain-n", 0, "power-of-two FFT domain size >= max circuit constraints")
	cmd.Flags().StringVar(&outPath, "out", "", "output initial Phase 1 transcript path")
	return cmd
}

func newZKMPCContributePhase1Cmd() *cobra.Command {
	var inPath, outPath string
	cmd := &cobra.Command{
		Use:   "contribute-phase1",
		Short: "Add a participant's entropy contribution to a Phase 1 transcript",
		RunE: func(_ *cobra.Command, _ []string) error {
			inSHA, outSHA, chal, err := zk.ContributePhase1(inPath, outPath)
			if err != nil {
				return err
			}
			fmt.Printf("Phase 1 contribution recorded:\n  in_sha3   : %s\n  out_sha3  : %s\n  challenge : %s\n", inSHA, outSHA, chal)
			return nil
		},
	}
	cmd.Flags().StringVar(&inPath, "in", "", "input Phase 1 transcript path")
	cmd.Flags().StringVar(&outPath, "out", "", "output updated Phase 1 transcript path")
	return cmd
}

func newZKMPCFinalizePhase1Cmd() *cobra.Command {
	var domainN uint64
	var beaconHex, outPath, summaryOut string
	var contribs []string
	cmd := &cobra.Command{
		Use:   "finalize-phase1",
		Short: "Verify Phase 1 contribution chain, apply public beacon, and write SrsCommons",
		RunE: func(_ *cobra.Command, args []string) error {
			beacon, err := decodeBeaconHex(beaconHex)
			if err != nil {
				return err
			}
			paths := append(append([]string(nil), contribs...), args...)
			summary, err := zk.FinalizePhase1(domainN, beacon, paths, outPath)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(summary, "", "  ")
			if err != nil {
				return err
			}
			if strings.TrimSpace(summaryOut) != "" {
				if err := writeBoundedJSONFile(summaryOut, raw); err != nil {
					return err
				}
			}
			fmt.Printf("Phase 1 finalized (N=%d, contribs=%d, commons_sha3=%s)\n",
				summary.DomainN, len(summary.Contributors), summary.CommonsFileSHA3)
			return nil
		},
	}
	cmd.Flags().Uint64Var(&domainN, "domain-n", 0, "power-of-two FFT domain size used in init-phase1")
	cmd.Flags().StringVar(&beaconHex, "beacon-hex", "", "hex-encoded public randomness beacon (>=16 bytes)")
	cmd.Flags().StringSliceVar(&contribs, "contrib", nil, "ordered Phase 1 contributor transcript paths")
	cmd.Flags().StringVar(&outPath, "out", "", "output sealed SrsCommons path")
	cmd.Flags().StringVar(&summaryOut, "summary", "", "optional output JSON path for Phase1Summary")
	return cmd
}

func newZKMPCInitPhase2Cmd() *cobra.Command {
	var circuit, commonsPath, outPath string
	cmd := &cobra.Command{
		Use:   "init-phase2",
		Short: "Initialize circuit-specific Phase 2 parameters from compiled R1CS and SrsCommons",
		RunE: func(_ *cobra.Command, _ []string) error {
			r1csHex, outSHA, dom, err := zk.InitPhase2(circuit, commonsPath, outPath)
			if err != nil {
				return err
			}
			fmt.Printf("Phase 2 initialized (circuit=%s, domain=%d, r1cs_sha3=%s, out_sha3=%s)\n",
				circuit, dom, r1csHex, outSHA)
			return nil
		},
	}
	cmd.Flags().StringVar(&circuit, "circuit", "", "circuit name: shield, unshield, transfer, rollup_tx")
	cmd.Flags().StringVar(&commonsPath, "commons", "", "path to sealed Phase 1 SrsCommons")
	cmd.Flags().StringVar(&outPath, "out", "", "output initial Phase 2 transcript path")
	return cmd
}

func newZKMPCContributePhase2Cmd() *cobra.Command {
	var inPath, outPath string
	cmd := &cobra.Command{
		Use:   "contribute-phase2",
		Short: "Add a participant's entropy contribution to a circuit Phase 2 transcript",
		RunE: func(_ *cobra.Command, _ []string) error {
			inSHA, outSHA, chal, err := zk.ContributePhase2(inPath, outPath)
			if err != nil {
				return err
			}
			fmt.Printf("Phase 2 contribution recorded:\n  in_sha3   : %s\n  out_sha3  : %s\n  challenge : %s\n", inSHA, outSHA, chal)
			return nil
		},
	}
	cmd.Flags().StringVar(&inPath, "in", "", "input Phase 2 transcript path")
	cmd.Flags().StringVar(&outPath, "out", "", "output updated Phase 2 transcript path")
	return cmd
}

func newZKMPCFinalizePhase2Cmd() *cobra.Command {
	var circuit, commonsPath, beaconHex, outDir, summaryOut string
	var contribs []string
	cmd := &cobra.Command{
		Use:   "finalize-phase2",
		Short: "Verify Phase 2 contributions, apply beacon, and emit circuit .pk and .vk keys",
		RunE: func(_ *cobra.Command, args []string) error {
			beacon, err := decodeBeaconHex(beaconHex)
			if err != nil {
				return err
			}
			paths := append(append([]string(nil), contribs...), args...)
			summary, err := zk.FinalizePhase2(circuit, commonsPath, beacon, paths, outDir)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(summary, "", "  ")
			if err != nil {
				return err
			}
			if strings.TrimSpace(summaryOut) != "" {
				if err := writeBoundedJSONFile(summaryOut, raw); err != nil {
					return err
				}
			}
			fmt.Printf("Phase 2 finalized (circuit=%s, vk_sha3=%s, pk_sha3=%s)\n",
				summary.Circuit, summary.VKSHA3, summary.PKSHA3)
			return nil
		},
	}
	cmd.Flags().StringVar(&circuit, "circuit", "", "circuit name: shield, unshield, transfer, rollup_tx")
	cmd.Flags().StringVar(&commonsPath, "commons", "", "path to sealed Phase 1 SrsCommons")
	cmd.Flags().StringVar(&beaconHex, "beacon-hex", "", "hex-encoded public randomness beacon (>=16 bytes)")
	cmd.Flags().StringSliceVar(&contribs, "contrib", nil, "ordered Phase 2 contributor transcript paths")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "output directory for verified <circuit>.pk and <circuit>.vk")
	cmd.Flags().StringVar(&summaryOut, "summary", "", "optional output JSON path for Phase2Summary")
	return cmd
}

func newZKMPCBuildManifestCmd() *cobra.Command {
	var phase1JSON, keyDir, outPath, network string
	var phase2JSONs []string
	var chainID uint64
	cmd := &cobra.Command{
		Use:   "build-manifest",
		Short: "Assemble ceremony_manifest.json from Phase 1/2 JSON summaries and generated keys",
		RunE: func(_ *cobra.Command, _ []string) error {
			p1Raw, err := readSmallTextFile(phase1JSON, 1024*1024)
			if err != nil {
				return err
			}
			var p1 zk.Phase1Summary
			if err := json.Unmarshal(p1Raw, &p1); err != nil {
				return fmt.Errorf("parse phase 1 summary: %w", err)
			}
			p2List := make([]zk.Phase2Summary, 0, len(phase2JSONs))
			for _, path := range phase2JSONs {
				b, err := readSmallTextFile(path, 1024*1024)
				if err != nil {
					return err
				}
				var s zk.Phase2Summary
				if err := json.Unmarshal(b, &s); err != nil {
					return fmt.Errorf("parse phase 2 summary %s: %w", path, err)
				}
				p2List = append(p2List, s)
			}
			m, err := zk.BuildCeremonyManifest(chainID, network, &p1, p2List, keyDir)
			if err != nil {
				return err
			}
			if err := zk.WriteCeremonyManifest(outPath, m); err != nil {
				return err
			}
			fmt.Printf("Ceremony manifest written to %s (bundle_sha3=%s)\n", outPath, m.ShieldedBundleVKSHA3)
			return nil
		},
	}
	cmd.Flags().Uint64Var(&chainID, "chain-id", core.ChainID, "ONX Chain ID")
	cmd.Flags().StringVar(&network, "network", "mainnet", "network label")
	cmd.Flags().StringVar(&phase1JSON, "phase1", "", "Phase1Summary JSON path")
	cmd.Flags().StringSliceVar(&phase2JSONs, "phase2", nil, "Phase2Summary JSON paths")
	cmd.Flags().StringVar(&keyDir, "key-dir", "", "directory containing finalized *.vk keys")
	cmd.Flags().StringVar(&outPath, "out", "", "output ceremony_manifest.json path")
	return cmd
}

func decodeBeaconHex(hexStr string) ([]byte, error) {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(hexStr), "0x"), "0X")
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) < zk.MinMPCBeaconBytes {
		return nil, fmt.Errorf("--beacon-hex must be hex encoding >= %d bytes", zk.MinMPCBeaconBytes)
	}
	return raw, nil
}

func writeBoundedJSONFile(path string, raw []byte) error {
	clean := filepath.Clean(path)
	if dir := filepath.Dir(clean); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	return os.WriteFile(clean, append(raw, '\n'), 0o600)
}

func readSmallTextFile(path string, maxBytes int64) ([]byte, error) {
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		return nil, err
	}
	if info.IsDir() || info.Size() <= 0 || info.Size() > maxBytes {
		return nil, fmt.Errorf("file %s size %d out of bounds", clean, info.Size())
	}
	return os.ReadFile(clean) // #nosec G304 -- operator-configured bounded CLI input path
}
