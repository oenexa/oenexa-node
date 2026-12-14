package main

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestReleaseCLI_ChecksumSignAndVerify(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "node-linux-amd64")
	if err := os.WriteFile(binPath, []byte("oenexa-release-payload-test"), 0o600); err != nil {
		t.Fatal(err)
	}

	digest, written, err := runReleaseChecksum(binPath, "", true)
	if err != nil {
		t.Fatalf("runReleaseChecksum: %v", err)
	}
	if written != binPath+".sha3sum" || len(digest) != 64 {
		t.Fatalf("unexpected checksum output digest=%q written=%q", digest, written)
	}

	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Zeroize()

	signedDigest, sigPath, shaPath, pubHex, err := runReleaseSign(binPath, "", true, w)
	if err != nil {
		t.Fatalf("runReleaseSign: %v", err)
	}
	if signedDigest != digest || sigPath != binPath+".sig" || shaPath != binPath+".sha3sum" {
		t.Fatalf("unexpected sign result: digest=%s sig=%s sha=%s", signedDigest, sigPath, shaPath)
	}
	if pubHex != hex.EncodeToString(w.PublicKey) {
		t.Fatalf("pubkey mismatch")
	}

	verifiedDigest, err := runReleaseVerify(binPath, "", "", []string{pubHex}, nil)
	if err != nil {
		t.Fatalf("runReleaseVerify: %v", err)
	}
	if verifiedDigest != digest {
		t.Fatalf("verified digest mismatch: want %s got %s", digest, verifiedDigest)
	}

	// Config fallback keys must also verify cleanly when --pubkey is omitted.
	if _, err := runReleaseVerify(binPath, "", "", nil, []string{pubHex}); err != nil {
		t.Fatalf("runReleaseVerify config fallback failed: %v", err)
	}

	// Missing keys must fail closed.
	if _, err := runReleaseVerify(binPath, "", "", nil, nil); err == nil {
		t.Fatal("expected failure without trusted pubkey")
	}

	// Tampered checksum file must fail closed.
	if err := os.WriteFile(shaPath, []byte("0000000000000000000000000000000000000000000000000000000000000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runReleaseVerify(binPath, shaPath, sigPath, []string{pubHex}, nil); err == nil {
		t.Fatal("expected verification failure on mismatched .sha3sum")
	}
}
