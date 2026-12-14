package upgrade

import (
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oenexa/oenexa/internal/crypto"
)

const maxMetadataFileBytes = 64 * 1024

func ensureRegularFile(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || clean == "." {
		return errors.New("file path is required")
	}
	info, err := os.Stat(clean)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("path %q is a directory", clean)
	}
	return nil
}

// VerifyFileChecksum checks that assetPath matches wantHex using constant-time comparison.
func VerifyFileChecksum(assetPath, wantHex string) error {
	if err := ensureRegularFile(assetPath); err != nil {
		return err
	}
	want := normalizeChecksum(wantHex)
	if !validChecksum(want) {
		return fmt.Errorf("invalid SHA-3-256 checksum %q", wantHex)
	}
	got, err := ComputeFileHash(assetPath)
	if err != nil {
		return fmt.Errorf("compute SHA-3-256: %w", err)
	}
	if len(got) != len(want) || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return fmt.Errorf("SHA-3-256 mismatch: want %s got %s", want, got)
	}
	return nil
}

// WriteChecksumFile computes SHA-3-256 of assetPath and writes "<hex>\n" to "<assetPath>.sha3sum".
func WriteChecksumFile(assetPath, outPath string) (digestHex, shaPath string, err error) {
	if err := ensureRegularFile(assetPath); err != nil {
		return "", "", err
	}
	digestHex, err = ComputeFileHash(assetPath)
	if err != nil {
		return "", "", fmt.Errorf("hash asset: %w", err)
	}
	shaPath = strings.TrimSpace(outPath)
	if shaPath == "" {
		shaPath = assetPath + ".sha3sum"
	}
	if err := os.WriteFile(shaPath, []byte(digestHex+"\n"), 0o600); err != nil {
		return "", "", fmt.Errorf("write checksum file: %w", err)
	}
	return digestHex, shaPath, nil
}

// SignReleaseAsset writes a detached ML-DSA-65 signature ("OENEXA-RELEASE-V1:<sha3>") to sigOutPath.
func SignReleaseAsset(assetPath, sigOutPath string, privKey []byte) (digestHex, outPath string, err error) {
	if err := ensureRegularFile(assetPath); err != nil {
		return "", "", err
	}
	digestHex, err = ComputeFileHash(assetPath)
	if err != nil {
		return "", "", fmt.Errorf("hash release asset: %w", err)
	}
	sig, err := SignReleaseFile(assetPath, privKey)
	if err != nil {
		return "", "", fmt.Errorf("sign release asset: %w", err)
	}
	outPath = strings.TrimSpace(sigOutPath)
	if outPath == "" {
		outPath = assetPath + ".sig"
	}
	if err := os.WriteFile(outPath, sig, 0o600); err != nil {
		return "", "", fmt.Errorf("write signature file: %w", err)
	}
	return digestHex, outPath, nil
}

// VerifyReleaseAsset verifies a local release binary against an optional .sha3sum file
// and a required detached ML-DSA-65 .sig file under trustedPubKeys.
func VerifyReleaseAsset(assetPath, shaPath, sigPath string, trustedPubKeys [][]byte) (string, error) {
	if err := ensureRegularFile(assetPath); err != nil {
		return "", err
	}
	if len(trustedPubKeys) == 0 {
		return "", errors.New("at least one trusted ML-DSA-65 public key is required")
	}

	if strings.TrimSpace(shaPath) != "" {
		if err := ensureRegularFile(shaPath); err != nil {
			return "", fmt.Errorf("checksum file: %w", err)
		}
		info, err := os.Stat(shaPath)
		if err != nil {
			return "", err
		}
		if info.Size() > maxMetadataFileBytes {
			return "", fmt.Errorf("checksum file exceeds %d bytes", maxMetadataFileBytes)
		}
		rawSHA, err := os.ReadFile(shaPath) // #nosec G304 -- operator-provided CLI path validated above
		if err != nil {
			return "", fmt.Errorf("read checksum file: %w", err)
		}
		if err := VerifyFileChecksum(assetPath, string(rawSHA)); err != nil {
			return "", err
		}
	}

	if strings.TrimSpace(sigPath) == "" {
		sigPath = assetPath + ".sig"
	}
	if err := ensureRegularFile(sigPath); err != nil {
		return "", fmt.Errorf("signature file: %w", err)
	}
	sigInfo, err := os.Stat(sigPath)
	if err != nil {
		return "", err
	}
	if sigInfo.Size() > int64(crypto.SignatureSize)+64 {
		return "", fmt.Errorf("signature file too large (%d bytes)", sigInfo.Size())
	}
	sigBytes, err := os.ReadFile(sigPath) // #nosec G304 -- operator-provided CLI path validated above
	if err != nil {
		return "", fmt.Errorf("read signature file: %w", err)
	}
	if err := VerifyReleaseSignature(assetPath, sigBytes, trustedPubKeys); err != nil {
		return "", err
	}
	return ComputeFileHash(assetPath)
}

// ParseReleasePubKeys decodes hex-encoded ML-DSA-65 maintainer public keys.
func ParseReleasePubKeys(hexEntries []string) ([][]byte, error) {
	var out [][]byte
	for _, entry := range hexEntries {
		for _, part := range strings.Split(entry, ",") {
			cleaned := strings.TrimSpace(part)
			if cleaned == "" {
				continue
			}
			cleaned = strings.TrimPrefix(strings.TrimPrefix(cleaned, "0x"), "0X")
			pk, err := hex.DecodeString(cleaned)
			if err != nil || len(pk) != crypto.PublicKeySize {
				return nil, fmt.Errorf("invalid ML-DSA-65 release public key (want %d hex bytes)", crypto.PublicKeySize)
			}
			out = append(out, pk)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no valid ML-DSA-65 public keys provided")
	}
	return out, nil
}
