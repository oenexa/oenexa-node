package upgrade

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
	"golang.org/x/crypto/sha3"
)

func TestDownload_RequiresChecksum(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("payload"))
	}))
	defer ts.Close()

	_, err := Download(context.Background(), &Release{
		DownloadURL: ts.URL,
		Checksum:    "",
	})
	if !errors.Is(err, ErrMissingChecksum) {
		t.Fatalf("expected ErrMissingChecksum when checksum is empty, got: %v", err)
	}
}

func TestDownload_EnforcesSizeCap(t *testing.T) {
	origCap := maxDownloadBytes
	maxDownloadBytes = 32
	defer func() { maxDownloadBytes = origCap }()

	payload := []byte(strings.Repeat("A", 64))
	sum := sha3.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer ts.Close()

	// Route executable path into a dedicated temp directory so we can verify cleanup.
	tmpDir := t.TempDir()
	fakeExe := filepath.Join(tmpDir, "oenexa-node")
	origExe := osExecutable
	osExecutable = func() (string, error) { return fakeExe, nil }
	defer func() { osExecutable = origExe }()

	_, err := Download(context.Background(), &Release{
		DownloadURL: ts.URL,
		Checksum:    sumHex,
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("expected max size exceeded error, got: %v", err)
	}

	entries, _ := os.ReadDir(tmpDir)
	if len(entries) != 0 {
		t.Fatalf("expected failed download temp files to be cleaned up, found %d files", len(entries))
	}
}

func TestDownload_DefaultClientHasTimeout(t *testing.T) {
	if defaultDownloadTimeout <= 0 {
		t.Fatalf("expected positive defaultDownloadTimeout, got %v", defaultDownloadTimeout)
	}
}

func TestVerifyReleaseSignature_MLDSA65(t *testing.T) {
	trusted, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	untrusted, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}

	binPath := filepath.Join(t.TempDir(), "oenexa-release")
	data := []byte("oenexa-production-binary-v2.0.0")
	if err := os.WriteFile(binPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	sig, err := SignReleaseFile(binPath, trusted.PrivateKey)
	if err != nil {
		t.Fatalf("SignReleaseFile: %v", err)
	}

	if err := VerifyReleaseSignature(binPath, sig, [][]byte{trusted.PublicKey}); err != nil {
		t.Fatalf("expected valid release signature to pass: %v", err)
	}
	if err := VerifyReleaseSignature(binPath, sig, [][]byte{untrusted.PublicKey}); err == nil {
		t.Fatal("expected untrusted public key to be rejected")
	}
	if err := VerifyReleaseSignature(binPath, nil, [][]byte{trusted.PublicKey}); err == nil {
		t.Fatal("expected empty signature to be rejected")
	}

	// Tamper with binary after signing.
	if err := os.WriteFile(binPath, []byte("tampered-binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyReleaseSignature(binPath, sig, [][]byte{trusted.PublicKey}); err == nil {
		t.Fatal("expected tampered binary to fail signature check")
	}
}

func TestManager_TrustedReleasePubKeysFailClosed(t *testing.T) {
	trusted, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}

	payload := []byte("signed-release-binary")
	sum := sha3.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	tmpSrc := filepath.Join(t.TempDir(), "rel.bin")
	if err := os.WriteFile(tmpSrc, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	sig, err := SignReleaseFile(tmpSrc, trusted.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}

	serveSig := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bin":
			_, _ = w.Write(payload)
		case "/bin.sig":
			if !serveSig {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	applied := false
	origApply := applyBinaryFunc
	applyBinaryFunc = func(path string) error {
		applied = true
		_ = os.Remove(path)
		return nil
	}
	defer func() { applyBinaryFunc = origApply }()

	// Missing .sig must abort when TrustedReleasePubKeys is configured.
	m1 := NewManager(Config{
		AutoApply:             true,
		TrustedReleasePubKeys: [][]byte{trusted.PublicKey},
	}, nil)
	m1.applyRelease(context.Background(), &Release{
		Version:     Version{Major: 9, Minor: 0, Patch: 0},
		DownloadURL: ts.URL + "/bin",
		Checksum:    sumHex,
	})
	if applied {
		t.Fatal("release without .sig should not have been applied when TrustedReleasePubKeys is set")
	}

	// Valid .sig must allow apply.
	serveSig = true
	m2 := NewManager(Config{
		AutoApply:             true,
		TrustedReleasePubKeys: [][]byte{trusted.PublicKey},
	}, nil)
	m2.applyRelease(context.Background(), &Release{
		Version:     Version{Major: 9, Minor: 0, Patch: 0},
		DownloadURL: ts.URL + "/bin",
		Checksum:    sumHex,
	})
	if !applied {
		t.Fatal("release with valid .sig should have been applied")
	}
}

func TestDownload_AcceptsChecksumVariants(t *testing.T) {
	payload := []byte("release-binary-checksum-variants")
	sum := sha3.Sum256(payload)
	lower := hex.EncodeToString(sum[:])

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer ts.Close()

	for _, form := range []string{lower, strings.ToUpper(lower), "0x" + lower, "  " + lower + "\n"} {
		path, err := Download(context.Background(), &Release{
			DownloadURL: ts.URL,
			Checksum:    form,
		})
		if err != nil {
			t.Fatalf("checksum form %q rejected: %v", form, err)
		}
		_ = os.Remove(path)
	}
}

func TestFetchLatestRelease_ChecksumFetchFailureFailsClosed(t *testing.T) {
	assetName := binaryAssetName()
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sha" {
			http.Error(w, "no checksum", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"tag_name":"v1.2.3","assets":[{"name":"` + assetName + `","browser_download_url":"http://example.invalid/bin"},{"name":"` + assetName + `.sha3sum","browser_download_url":"` + ts.URL + `/sha"}]}`))
	}))
	defer ts.Close()

	if _, err := FetchLatestRelease(context.Background(), ts.URL); err == nil {
		t.Fatal("expected FetchLatestRelease to fail when the checksum asset is unavailable")
	}
}

func TestScheduler_RejectsNonValidatorProposer(t *testing.T) {
	valA, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}

	s := NewScheduler(1, nil)
	s.SetValidatorChecker(func(addr [crypto.AddressSize]byte) bool {
		return addr == valA.Address
	})

	pBad := makeProposal(outsider, "v4.0.0", 100)
	if err := pBad.Sign(outsider.PrivateKey); err != nil {
		t.Fatal(err)
	}
	ok, err := s.AddProposal(pBad)
	if ok || !errors.Is(err, ErrUnauthorizedProposer) {
		t.Fatalf("expected ErrUnauthorizedProposer for outsider, got ok=%v err=%v", ok, err)
	}

	pGood := makeProposal(valA, "v4.0.0", 100)
	if err := pGood.Sign(valA.PrivateKey); err != nil {
		t.Fatal(err)
	}
	ok, err = s.AddProposal(pGood)
	if err != nil || !ok {
		t.Fatalf("expected active validator proposal to reach quorum: ok=%v err=%v", ok, err)
	}
}
