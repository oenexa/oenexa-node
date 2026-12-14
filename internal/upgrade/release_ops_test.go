package upgrade

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestReleaseOps_WriteChecksumAndVerifyLifecycle(t *testing.T) {
	dir := t.TempDir()
	assetPath := filepath.Join(dir, "node-linux-amd64")
	if err := os.WriteFile(assetPath, []byte("oenexa-reproducible-binary-v1.0.0"), 0o600); err != nil {
		t.Fatal(err)
	}

	digest, shaPath, err := WriteChecksumFile(assetPath, "")
	if err != nil {
		t.Fatalf("WriteChecksumFile: %v", err)
	}
	if shaPath != assetPath+".sha3sum" {
		t.Fatalf("unexpected sha path %q", shaPath)
	}
	if err := VerifyFileChecksum(assetPath, digest); err != nil {
		t.Fatalf("VerifyFileChecksum failed: %v", err)
	}
	// Multi-column GNU/SHA3SUMS format must also verify cleanly.
	if err := VerifyFileChecksum(assetPath, digest+"  node-linux-amd64\n"); err != nil {
		t.Fatalf("VerifyFileChecksum multi-column failed: %v", err)
	}
	if err := VerifyFileChecksum(assetPath, strings.Repeat("0", 64)); err == nil {
		t.Fatal("expected mismatch error for wrong checksum")
	}

	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Zeroize()

	signedDigest, sigPath, err := SignReleaseAsset(assetPath, "", w.PrivateKey)
	if err != nil {
		t.Fatalf("SignReleaseAsset: %v", err)
	}
	if signedDigest != digest {
		t.Fatalf("digest mismatch: want %s got %s", digest, signedDigest)
	}
	if sigPath != assetPath+".sig" {
		t.Fatalf("unexpected sig path %q", sigPath)
	}

	parsedKeys, err := ParseReleasePubKeys([]string{"0x" + hex.EncodeToString(w.PublicKey)})
	if err != nil {
		t.Fatalf("ParseReleasePubKeys: %v", err)
	}

	verifiedDigest, err := VerifyReleaseAsset(assetPath, shaPath, sigPath, parsedKeys)
	if err != nil {
		t.Fatalf("VerifyReleaseAsset: %v", err)
	}
	if verifiedDigest != digest {
		t.Fatalf("verified digest mismatch: want %s got %s", digest, verifiedDigest)
	}

	// Untrusted key must fail closed.
	other, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	defer other.Zeroize()
	if _, err := VerifyReleaseAsset(assetPath, shaPath, sigPath, [][]byte{other.PublicKey}); err == nil {
		t.Fatal("expected VerifyReleaseAsset to reject untrusted pubkey")
	}

	// Tampered binary must fail closed.
	if err := os.WriteFile(assetPath, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyReleaseAsset(assetPath, shaPath, sigPath, parsedKeys); err == nil {
		t.Fatal("expected VerifyReleaseAsset to reject tampered binary")
	}
}

func TestFetchLatestRelease_AliasedAssetAndExplicitSignatureURL(t *testing.T) {
	altName := "oenexa-" + binaryAssetName()
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v2.1.0",
				"html_url": "https://github.com/oenexa/oenexa-node/releases/tag/v2.1.0",
				"assets": []map[string]any{
					{"name": altName, "browser_download_url": ts.URL + "/cdn/asset/123"},
					{"name": altName + ".sha3sum", "browser_download_url": ts.URL + "/cdn/sha/456"},
					{"name": altName + ".sig", "browser_download_url": ts.URL + "/cdn/sig/789"},
				},
			})
		case "/cdn/sha/456":
			_, _ = w.Write([]byte(strings.Repeat("a", 64) + "  " + altName + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	rel, err := FetchLatestRelease(context.Background(), ts.URL+"/latest")
	if err != nil {
		t.Fatalf("FetchLatestRelease: %v", err)
	}
	if rel.Checksum != strings.Repeat("a", 64) {
		t.Fatalf("unexpected normalized checksum: %q", rel.Checksum)
	}
	if rel.SignatureURL != ts.URL+"/cdn/sig/789" {
		t.Fatalf("expected explicit SignatureURL, got %q", rel.SignatureURL)
	}
}

func TestParseReleasePubKeys_RejectsInvalidInputs(t *testing.T) {
	if _, err := ParseReleasePubKeys(nil); err == nil {
		t.Fatal("expected error for empty pubkey list")
	}
	if _, err := ParseReleasePubKeys([]string{"not-hex"}); err == nil {
		t.Fatal("expected error for invalid hex pubkey")
	}
	if _, err := ParseReleasePubKeys([]string{"deadbeef"}); err == nil {
		t.Fatal("expected error for wrong pubkey byte length")
	}
}
