package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/upgrade"
)

var (
	flagChecksumFile  string
	flagChecksumOut   string
	flagChecksumWrite bool

	flagSignFile      string
	flagSignOut       string
	flagSignWriteSHA3 bool

	flagVerifyFile    string
	flagVerifySHA3    string
	flagVerifySig     string
	flagVerifyPubKeys []string
)

var releaseCmd = &cobra.Command{
	Use:   "release",
	Short: "Generate checksums, sign, and verify reproducible ONX Chain release artifacts",
}

func runReleaseChecksum(filePath, outPath string, write bool) (digestHex, writtenPath string, err error) {
	if strings.TrimSpace(filePath) == "" {
		return "", "", errors.New("--file is required")
	}
	if !write {
		digestHex, err = upgrade.ComputeFileHash(filePath)
		return digestHex, "", err
	}
	return upgrade.WriteChecksumFile(filePath, outPath)
}

func runReleaseSign(filePath, sigOutPath string, writeSHA3 bool, signer *crypto.Wallet) (digestHex, sigPath, shaPath, pubHex string, err error) {
	if strings.TrimSpace(filePath) == "" {
		return "", "", "", "", errors.New("--file is required")
	}
	if signer == nil {
		return "", "", "", "", errors.New("unlocked maintainer wallet is required")
	}
	if writeSHA3 {
		_, shaPath, err = upgrade.WriteChecksumFile(filePath, "")
		if err != nil {
			return "", "", "", "", err
		}
	}
	digestHex, sigPath, err = upgrade.SignReleaseAsset(filePath, sigOutPath, signer.PrivateKey)
	if err != nil {
		return "", "", shaPath, "", err
	}
	return digestHex, sigPath, shaPath, hex.EncodeToString(signer.PublicKey), nil
}

func runReleaseVerify(filePath, shaPath, sigPath string, pubKeyArgs, configKeys []string) (string, error) {
	if strings.TrimSpace(filePath) == "" {
		return "", errors.New("--file is required")
	}
	rawKeys := pubKeyArgs
	if len(rawKeys) == 0 {
		rawKeys = configKeys
	}
	pubKeys, err := upgrade.ParseReleasePubKeys(rawKeys)
	if err != nil {
		return "", fmt.Errorf("trusted release public keys: %w (pass --pubkey or set upgrade.trusted_release_pubkeys)", err)
	}
	if strings.TrimSpace(shaPath) == "" {
		defaultSHA := filePath + ".sha3sum"
		if _, statErr := os.Stat(defaultSHA); statErr == nil {
			shaPath = defaultSHA
		}
	}
	return upgrade.VerifyReleaseAsset(filePath, shaPath, sigPath, pubKeys)
}

var releaseChecksumCmd = &cobra.Command{
	Use:   "checksum",
	Short: "Compute and optionally write the SHA-3-256 digest (.sha3sum) of a file",
	RunE: func(_ *cobra.Command, _ []string) error {
		digest, written, err := runReleaseChecksum(flagChecksumFile, flagChecksumOut, flagChecksumWrite)
		if err != nil {
			return err
		}
		fmt.Printf("sha3-256 : %s\n", digest)
		if written != "" {
			fmt.Printf("written  : %s\n", written)
		}
		return nil
	},
}

var releaseSignCmd = &cobra.Command{
	Use:   "sign",
	Short: "Sign a release binary using an encrypted ML-DSA-65 maintainer keystore",
	RunE: func(_ *cobra.Command, _ []string) error {
		w, err := unlockKeystore()
		if err != nil {
			return err
		}
		defer w.Zeroize()

		digest, sigPath, shaPath, pubHex, err := runReleaseSign(
			flagSignFile,
			flagSignOut,
			flagSignWriteSHA3,
			w,
		)
		if err != nil {
			return err
		}
		fmt.Printf("✓ Signed release artifact: %s\n", flagSignFile)
		fmt.Printf("  sha3-256  : %s\n", digest)
		if shaPath != "" {
			fmt.Printf("  checksum  : %s\n", shaPath)
		}
		fmt.Printf("  signature : %s\n", sigPath)
		fmt.Printf("  pubkey    : %s\n", pubHex)
		return nil
	},
}

var releaseVerifyCmd = &cobra.Command{
	Use:   "verify",
	Short: "Verify a release binary's SHA-3-256 digest and ML-DSA-65 detached signature",
	RunE: func(_ *cobra.Command, _ []string) error {
		var cfgKeys []string
		if flagConfig != "" {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			cfgKeys = cfg.Upgrade.TrustedReleasePubKeys
		}
		digest, err := runReleaseVerify(
			flagVerifyFile,
			flagVerifySHA3,
			flagVerifySig,
			flagVerifyPubKeys,
			cfgKeys,
		)
		if err != nil {
			return err
		}
		fmt.Printf("✓ Verified ML-DSA-65 release signature & SHA-3-256 digest\n")
		fmt.Printf("  asset    : %s\n", flagVerifyFile)
		fmt.Printf("  sha3-256 : %s\n", digest)
		return nil
	},
}

var releasePubkeyCmd = &cobra.Command{
	Use:   "pubkey",
	Short: "Print the ML-DSA-65 maintainer public key hex from an encrypted keystore",
	RunE: func(_ *cobra.Command, _ []string) error {
		w, err := unlockKeystore()
		if err != nil {
			return err
		}
		defer w.Zeroize()

		fmt.Printf("Address : %s\n", crypto.AddressToHex(w.Address))
		fmt.Printf("PubKey  : %s\n", hex.EncodeToString(w.PublicKey))
		return nil
	},
}

func init() {
	releaseChecksumCmd.Flags().StringVar(&flagChecksumFile, "file", "", "path to release binary or archive")
	releaseChecksumCmd.Flags().StringVar(&flagChecksumOut, "out", "", "optional output .sha3sum path (defaults to <file>.sha3sum)")
	releaseChecksumCmd.Flags().BoolVar(&flagChecksumWrite, "write", false, "write <file>.sha3sum alongside printing the digest")

	releaseSignCmd.Flags().StringVar(&flagSignFile, "file", "", "path to release binary")
	releaseSignCmd.Flags().StringVar(&flagSignOut, "out", "", "optional output .sig path (defaults to <file>.sig)")
	releaseSignCmd.Flags().BoolVar(&flagSignWriteSHA3, "write-sha3", true, "also write <file>.sha3sum")

	releaseVerifyCmd.Flags().StringVar(&flagVerifyFile, "file", "", "path to release binary")
	releaseVerifyCmd.Flags().StringVar(&flagVerifySHA3, "sha3", "", "optional .sha3sum path (auto-detects <file>.sha3sum if present)")
	releaseVerifyCmd.Flags().StringVar(&flagVerifySig, "sig", "", "optional .sig path (defaults to <file>.sig)")
	releaseVerifyCmd.Flags().StringSliceVar(&flagVerifyPubKeys, "pubkey", nil, "trusted ML-DSA-65 public key hex (defaults to config upgrade.trusted_release_pubkeys)")

	releaseCmd.AddCommand(releaseChecksumCmd)
	releaseCmd.AddCommand(releaseSignCmd)
	releaseCmd.AddCommand(releaseVerifyCmd)
	releaseCmd.AddCommand(releasePubkeyCmd)
}
