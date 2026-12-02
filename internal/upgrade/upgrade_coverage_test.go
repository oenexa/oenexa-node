package upgrade

import (
	"context"
	"crypto/sha3"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestCurrent_Fallback(t *testing.T) {
	orig := version
	defer func() { version = orig }()

	version = "invalid_version_string"
	cur := Current()
	if cur.Major != 1 || cur.Minor != 0 || cur.Patch != 0 {
		t.Errorf("expected fallback 1.0.0, got %v", cur)
	}
}

func TestProposal_SignAndVerify_EdgeCases(t *testing.T) {
	p := &Proposal{
		TargetHeight: 100,
	}

	// Sign with short key
	err := p.Sign([]byte("short"))
	if err == nil {
		t.Fatal("expected error signing with short key")
	}

	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}

	p.Proposer = w.Address
	p.PublicKey = w.PublicKey

	// Sign with valid key
	if err := p.Sign(w.PrivateKey); err != nil {
		t.Fatal(err)
	}

	// Verify valid
	ok, err := p.Verify()
	if err != nil || !ok {
		t.Fatalf("expected verify true, got %v, %v", ok, err)
	}

	// Verify short public key
	p.PublicKey = []byte("short")
	ok, _ = p.Verify()
	if ok {
		t.Fatal("expected false for short public key")
	}

	// Verify proposer address mismatch
	p.PublicKey = w.PublicKey
	var fakeAddr [crypto.AddressSize]byte
	fakeAddr[0] = 99
	p.Proposer = fakeAddr
	ok, _ = p.Verify()
	if ok {
		t.Fatal("expected false for mismatched proposer address")
	}
}

func TestDownloader_ComputeFileHash(t *testing.T) {
	tmp, err := os.CreateTemp("", "hash-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())

	content := []byte("hello-quantum-upgrade")
	_, _ = tmp.Write(content)
	_ = tmp.Close()

	hash, err := ComputeFileHash(tmp.Name())
	if err != nil {
		t.Fatal(err)
	}

	expected := sha3.Sum256(content)
	if hash != hex.EncodeToString(expected[:]) {
		t.Fatalf("expected %s got %s", hex.EncodeToString(expected[:]), hash)
	}

	// Non-existent file
	_, err = ComputeFileHash("non_existent_file_path_12345.bin")
	if err == nil {
		t.Fatal("expected error for non-existent file")
	}

	// Directory path (fails on read)
	_, _ = ComputeFileHash(os.TempDir())
}

func TestDownloader_Download_Scenarios(t *testing.T) {
	binaryContent := []byte("mock-node-binary-content-12345")
	h := sha3.Sum256(binaryContent)
	checksumHex := hex.EncodeToString(h[:])

	// Mock server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/binary":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(binaryContent)
		case "/error":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	ctx := context.Background()

	// 1. Success with checksum
	rel := &Release{
		DownloadURL: ts.URL + "/binary",
		Checksum:    checksumHex,
	}
	path, err := Download(ctx, rel)
	if err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	defer os.Remove(path)

	// 2. Empty checksum must be rejected (fail-closed)
	relEmpty := &Release{
		DownloadURL: ts.URL + "/binary",
	}
	if _, err := Download(ctx, relEmpty); !errors.Is(err, ErrMissingChecksum) {
		t.Fatalf("expected ErrMissingChecksum without checksum, got: %v", err)
	}

	// 3. Checksum mismatch
	relMismatch := &Release{
		DownloadURL: ts.URL + "/binary",
		Checksum:    "bad_checksum_deadbeef",
	}
	_, err = Download(ctx, relMismatch)
	if err == nil {
		t.Fatal("expected checksum mismatch error")
	}

	// 4. HTTP error
	relErr := &Release{
		DownloadURL: ts.URL + "/error",
		Checksum:    checksumHex,
	}
	_, err = Download(ctx, relErr)
	if err == nil {
		t.Fatal("expected HTTP error")
	}

	// 5. Bad request URL
	relBad := &Release{
		DownloadURL: "http://invalid-url-that-does-not-exist:12345/fail",
		Checksum:    checksumHex,
	}
	_, err = Download(ctx, relBad)
	if err == nil {
		t.Fatal("expected network error")
	}

	// 6. osExecutable failure
	origExe := osExecutable
	defer func() { osExecutable = origExe }()
	osExecutable = func() (string, error) {
		return "", errors.New("cannot resolve executable")
	}
	_, err = Download(ctx, rel)
	if err == nil {
		t.Fatal("expected error on osExecutable failure in Download")
	}
	osExecutable = origExe

	// 7. createTemp failure
	origTemp := createTemp
	defer func() { createTemp = origTemp }()
	createTemp = func(dir, pattern string) (*os.File, error) {
		return nil, errors.New("cannot create temp file")
	}
	_, err = Download(ctx, rel)
	if err == nil {
		t.Fatal("expected error on createTemp failure in Download")
	}
	createTemp = origTemp

	// 8. chmod failure
	origChmod := chmod
	defer func() { chmod = origChmod }()
	chmod = func(name string, mode os.FileMode) error {
		return errors.New("chmod error")
	}
	_, err = Download(ctx, rel)
	if err == nil {
		t.Fatal("expected error on chmod failure in Download")
	}
	chmod = origChmod

	// 9. bad request URL
	_, err = Download(ctx, &Release{DownloadURL: "://invalid-url", Checksum: checksumHex})
	if err == nil {
		t.Fatal("expected error on bad URL in Download")
	}

	// 10. closeFile failure
	origClose := closeFile
	defer func() { closeFile = origClose }()
	closeFile = func(f *os.File) error {
		_ = f.Close()
		return errors.New("flush failed")
	}
	_, err = Download(ctx, rel)
	if err == nil {
		t.Fatal("expected error on closeFile failure in Download")
	}
	closeFile = origClose

	// 11. io.Copy failure via truncated response
	tsAbort := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("short"))
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, _ := hj.Hijack()
			conn.Close()
		}
	}))
	defer tsAbort.Close()

	_, err = Download(ctx, &Release{DownloadURL: tsAbort.URL, Checksum: checksumHex})
	if err == nil {
		t.Fatal("expected io.Copy error on aborted download")
	}
}
