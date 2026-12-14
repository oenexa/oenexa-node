package upgrade

import (
	"context"
	"crypto/sha3"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

func validateUpgradeURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		if u.Hostname() == "" {
			return errors.New("missing hostname in HTTPS URL")
		}
		return nil
	}
	if scheme == "http" {
		host := strings.ToLower(u.Hostname())
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
		return fmt.Errorf("plaintext http disallowed for non-loopback host %q (use https)", host)
	}
	return fmt.Errorf("unsupported URL scheme %q (require https)", u.Scheme)
}

func newSecureHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			return validateUpgradeURL(req.URL.String())
		},
	}
}

const (
	defaultDownloadTimeout = 10 * time.Minute
	releaseSigDomain       = "OENEXA-RELEASE-V1:"
)

// ErrMissingChecksum is returned when a release omits its SHA-3-256 digest.
var ErrMissingChecksum = errors.New("missing required SHA-3-256 checksum")

// normalizeChecksum accepts the common hex digest spellings (upper/lower case,
// optional 0x prefix, surrounding whitespace, or "<hex>  <filename>" lines)
// used by release metadata and SHA3SUMS manifests.
func normalizeChecksum(s string) string {
	s = strings.TrimSpace(s)
	if fields := strings.Fields(s); len(fields) > 0 {
		s = fields[0]
	}
	s = strings.TrimPrefix(s, "0x")
	s = strings.TrimPrefix(s, "0X")
	return strings.ToLower(s)
}

func validChecksum(s string) bool {
	raw, err := hex.DecodeString(s)
	return err == nil && len(raw) == 32 // SHA3-256 digest size
}

var (
	maxDownloadBytes int64 = 256 << 20 // 256 MiB safety cap on release binaries
	createTemp             = os.CreateTemp
	chmod                  = os.Chmod
	closeFile              = func(f *os.File) error { return f.Close() }
)

// Download fetches a release binary, streams it to a temp file in the same
// directory as the running executable, and verifies its SHA-3-256 checksum.
// Returns the path of the verified temp file.
func Download(ctx context.Context, rel *Release) (string, error) {
	if rel == nil || strings.TrimSpace(rel.DownloadURL) == "" {
		return "", errors.New("missing release download URL")
	}
	if err := validateUpgradeURL(rel.DownloadURL); err != nil {
		return "", fmt.Errorf("unsafe download URL: %w", err)
	}
	expectedChecksum := normalizeChecksum(rel.Checksum)
	if expectedChecksum == "" {
		return "", ErrMissingChecksum
	}
	if !validChecksum(expectedChecksum) {
		return "", fmt.Errorf("invalid SHA-3-256 checksum format: %q", rel.Checksum)
	}

	// Resolve destination directory (same as the running binary so that an
	// atomic rename later stays on the same filesystem / partition).
	exePath, err := osExecutable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	exeDir := filepath.Dir(exePath)

	tmp, err := createTemp(exeDir, "node-upgrade-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create a temp file: %w", err)
	}
	tmpPath := tmp.Name()

	// Ensure the temp file is removed on error.
	success := false
	defer func() {
		if !success {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	// Stream the binary with an upper bound on both duration and payload size.
	client := newSecureHTTPClient(defaultDownloadTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.DownloadURL, nil)
	if err != nil {
		return "", fmt.Errorf("build download request: %w", err)
	}
	req.Header.Set("User-Agent", "OENEXA-node/"+Current().String())

	resp, err := client.Do(req) // #nosec G704 -- URL originates from operator/release metadata configuration
	if err != nil {
		return "", fmt.Errorf("download binary: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}

	// Write + hash simultaneously, enforcing maxDownloadBytes.
	h := sha3.New256()
	w := io.MultiWriter(tmp, h)
	written, err := io.Copy(w, io.LimitReader(resp.Body, maxDownloadBytes+1))
	if err != nil {
		return "", fmt.Errorf("write binary: %w", err)
	}
	if written > maxDownloadBytes {
		return "", fmt.Errorf("release binary exceeds maximum allowed size (%d bytes)", maxDownloadBytes)
	}
	if err := closeFile(tmp); err != nil {
		return "", fmt.Errorf("flush temp file: %w", err)
	}

	got := hex.EncodeToString(h.Sum(nil))
	if len(got) != len(expectedChecksum) || subtle.ConstantTimeCompare([]byte(got), []byte(expectedChecksum)) != 1 {
		return "", fmt.Errorf("checksum mismatch: want %s got %s", expectedChecksum, got)
	}

	// Make the temp file executable (owner rwx, group rx, no world permissions).
	if err := chmod(tmpPath, 0o750); err != nil { // #nosec G302 -- upgraded binary requires execute bit
		return "", fmt.Errorf("chmod: %w", err)
	}

	success = true
	return tmpPath, nil
}

// SignReleaseFile produces an ML-DSA-65 detached signature over the binary's SHA-3-256 digest.
func SignReleaseFile(path string, privKey []byte) ([]byte, error) {
	digestHex, err := ComputeFileHash(path)
	if err != nil {
		return nil, fmt.Errorf("hash release binary: %w", err)
	}
	return crypto.Sign(privKey, []byte(releaseSigDomain+digestHex))
}

// VerifyReleaseSignature checks an ML-DSA-65 signature over the binary's SHA-3-256
// digest against one of trustedPubKeys.
func VerifyReleaseSignature(path string, sigBytes []byte, trustedPubKeys [][]byte) error {
	if len(trustedPubKeys) == 0 {
		return errors.New("no trusted release public keys configured")
	}
	if len(sigBytes) != crypto.SignatureSize {
		return fmt.Errorf("invalid release signature length: got %d want %d", len(sigBytes), crypto.SignatureSize)
	}
	digestHex, err := ComputeFileHash(path)
	if err != nil {
		return fmt.Errorf("hash release binary: %w", err)
	}
	msg := []byte(releaseSigDomain + digestHex)
	for _, pk := range trustedPubKeys {
		if len(pk) != crypto.PublicKeySize {
			continue
		}
		ok, err := crypto.Verify(pk, msg, sigBytes)
		if err == nil && ok {
			return nil
		}
	}
	return errors.New("release signature did not match any trusted maintainer public key")
}

// fetchReleaseSignature downloads a detached ML-DSA-65 signature from sigURL.
func fetchReleaseSignature(ctx context.Context, sigURL string) ([]byte, error) {
	if err := validateUpgradeURL(sigURL); err != nil {
		return nil, fmt.Errorf("unsafe signature URL: %w", err)
	}
	client := newSecureHTTPClient(30 * time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sigURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build signature request: %w", err)
	}
	req.Header.Set("User-Agent", "OENEXA-node/"+Current().String())

	resp, err := client.Do(req) // #nosec G704 -- URL derived from operator/release metadata configuration
	if err != nil {
		return nil, fmt.Errorf("fetch signature: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("signature endpoint returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(crypto.SignatureSize)+64))
	if err != nil {
		return nil, fmt.Errorf("read signature: %w", err)
	}
	return data, nil
}

// ComputeFileHash returns the SHA-3-256 hex digest of a file on disk.
func ComputeFileHash(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- hashes local upgrade binary path computed/verified by upgrade manager
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha3.New256()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
