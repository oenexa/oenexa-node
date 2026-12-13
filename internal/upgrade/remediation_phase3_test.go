package upgrade

import (
	"context"
	"crypto/sha3"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase3_UpgradeURLSecurityAndTimelockOverflow(t *testing.T) {
	if err := validateUpgradeURL("http://attacker.example.com/release.bin"); err == nil {
		t.Fatal("expected remote plaintext http:// download URL to be rejected")
	}
	if err := validateUpgradeURL("https://releases.oenexa.com/node-linux-amd64"); err != nil {
		t.Fatalf("expected https URL accepted, got %v", err)
	}
	if err := validateUpgradeURL("http://127.0.0.1:8080/node"); err != nil {
		t.Fatalf("expected loopback HTTP accepted for local tests, got %v", err)
	}

	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	s := NewScheduler(1, nil)
	s.OnBlock(math.MaxUint64 - 5)
	s.SetMinActivationDelay(100)

	// TargetHeight 10 must NOT bypass timelock via uint64 wraparound of (MaxUint64-5)+100!
	p := makeProposal(w, "v9.9.9", 10)
	if err := p.Sign(w.PrivateKey); err != nil {
		t.Fatal(err)
	}
	_, err = s.AddProposal(p)
	if !errors.Is(err, ErrTimelockViolation) {
		t.Fatalf("expected ErrTimelockViolation on uint64 height wraparound, got %v", err)
	}
}

func TestPhase3_ManagerRequireSignedReleasesAndPreApplyHook(t *testing.T) {
	payload := []byte("signed-node-binary-v3")
	sum := sha3.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sig") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer ts.Close()

	var events []string
	origApply := applyBinaryFunc
	applyBinaryFunc = func(path string) error {
		events = append(events, "apply")
		_ = os.Remove(path)
		return nil
	}
	defer func() { applyBinaryFunc = origApply }()

	// 1. RequireSignedReleases with no TrustedReleasePubKeys fails closed!
	mFail := NewManager(Config{
		AutoApply:             true,
		RequireSignedReleases: true,
		PreApplyHook:          func() { events = append(events, "pre_apply") },
	}, nil)
	mFail.applyRelease(context.Background(), &Release{
		Version:     Version{Major: 3, Minor: 0, Patch: 0},
		DownloadURL: ts.URL + "/bin",
		Checksum:    sumHex,
	})
	if len(events) != 0 {
		t.Fatalf("expected unsigned release aborted before hook/apply, got events=%v", events)
	}

	// 2. Non-RequireSignedReleases calls PreApplyHook cleanly right before applyBinaryFunc.
	events = nil
	mHook := NewManager(Config{
		AutoApply:    true,
		PreApplyHook: func() { events = append(events, "pre_apply") },
	}, nil)
	mHook.applyRelease(context.Background(), &Release{
		Version:     Version{Major: 3, Minor: 0, Patch: 0},
		DownloadURL: ts.URL + "/bin",
		Checksum:    sumHex,
	})
	if len(events) != 2 || events[0] != "pre_apply" || events[1] != "apply" {
		t.Fatalf("expected [pre_apply apply] order, got %v", events)
	}
}
