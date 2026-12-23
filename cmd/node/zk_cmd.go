package main

import (
	"crypto/sha3"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oenexa/oenexa/internal/zk"
)

var (
	flagZKDir           string
	flagZKOutDir        string
	flagZKPinSHA3       string
	flagZKIncludeRollup bool
)

var zkCmd = &cobra.Command{
	Use:   "zk",
	Short: "Manage and verify Groth16 BN254 shielded and rollup key bundles",
}

func runZKVerifyKeys(dir, pinSHA3 string) (shieldDigest, rollupDigest string, hasRollup bool, err error) {
	if strings.TrimSpace(dir) == "" {
		return "", "", false, errors.New("--dir is required")
	}
	vks, err := zk.LoadShieldedVerifyingKeys(dir, pinSHA3)
	if err != nil {
		return "", "", false, err
	}
	shieldDigest, err = vks.DigestHex()
	if err != nil {
		return "", "", false, err
	}
	rollupPath := filepath.Join(filepath.Clean(dir), "rollup_tx.vk")
	if _, statErr := os.Stat(rollupPath); statErr == nil {
		hasRollup = true
		rVK, rErr := zk.LoadRollupVerifyingKey(dir, "")
		if rErr != nil {
			return "", "", true, rErr
		}
		raw, mErr := zk.MarshalVerifyingKey(rVK)
		if mErr != nil {
			return "", "", true, mErr
		}
		rSum := sha3.Sum256(raw)
		rollupDigest = hex.EncodeToString(rSum[:])
	}
	return shieldDigest, rollupDigest, hasRollup, nil
}

func runZKSetupDev(outDir string, includeRollup bool) (shieldDigest, rollupDigest string, err error) {
	if strings.TrimSpace(outDir) == "" {
		return "", "", errors.New("--out is required")
	}
	keys, err := zk.SetupDevShieldedKeys()
	if err != nil {
		return "", "", err
	}
	if err := keys.SaveBundleDir(outDir); err != nil {
		return "", "", err
	}
	shieldDigest, err = keys.VK.DigestHex()
	if err != nil {
		return "", "", err
	}
	if includeRollup {
		rKeys, rErr := zk.SetupDevRollupKeys()
		if rErr != nil {
			return "", "", rErr
		}
		rollupDigest, err = zk.SaveRollupVKDir(outDir, rKeys.VK)
		if err != nil {
			return "", "", err
		}
	}
	return shieldDigest, rollupDigest, nil
}

var zkVerifyKeysCmd = &cobra.Command{
	Use:   "verify-keys",
	Short: "Verify Groth16 VerifyingKey integrity and print SHA-3-256 fingerprint",
	RunE: func(_ *cobra.Command, _ []string) error {
		sDigest, rDigest, hasRollup, err := runZKVerifyKeys(flagZKDir, flagZKPinSHA3)
		if err != nil {
			return err
		}
		fmt.Printf("✓ Verified Groth16 BN254 shielded VerifyingKeys in %s\n", flagZKDir)
		fmt.Printf("  verifying_key_sha3 : %s\n", sDigest)
		if hasRollup {
			fmt.Printf("  rollup_vk_sha3     : %s\n", rDigest)
		}
		return nil
	},
}

var zkSetupDevCmd = &cobra.Command{
	Use:   "setup-dev",
	Short: "Generate NON-PRODUCTION devnet Groth16 proving and verifying keys",
	RunE: func(_ *cobra.Command, _ []string) error {
		fmt.Println("WARNING: Generating single-party NON-PRODUCTION development keys.")
		fmt.Println("WARNING: Public mainnet MUST use externally audited MPC ceremony keys.")
		sDigest, rDigest, err := runZKSetupDev(flagZKOutDir, flagZKIncludeRollup)
		if err != nil {
			return err
		}
		fmt.Printf("✓ Devnet Groth16 bundle written to %s\n\n", flagZKOutDir)
		fmt.Printf("[zk]\nenabled = true\nverifying_key_dir = %q\nverifying_key_sha3 = %q\n", flagZKOutDir, sDigest)
		if rDigest != "" {
			fmt.Printf("# rollup_tx.vk sha3 = %s\n", rDigest)
		}
		return nil
	},
}

func init() {
	zkVerifyKeysCmd.Flags().StringVar(&flagZKDir, "dir", "", "directory containing shield.vk, unshield.vk, and transfer.vk")
	zkVerifyKeysCmd.Flags().StringVar(&flagZKPinSHA3, "sha3", "", "optional expected 64-char SHA-3-256 hex fingerprint")

	zkSetupDevCmd.Flags().StringVar(&flagZKOutDir, "out", "", "output directory for generated devnet *.pk and *.vk files")
	zkSetupDevCmd.Flags().BoolVar(&flagZKIncludeRollup, "include-rollup", false, "also generate rollup_tx.vk for L2 validity verification")

	zkCmd.AddCommand(zkVerifyKeysCmd)
	zkCmd.AddCommand(zkSetupDevCmd)
	zkCmd.AddCommand(newZKAuditCmd())
	zkCmd.AddCommand(newZKMPCCmd())
}
