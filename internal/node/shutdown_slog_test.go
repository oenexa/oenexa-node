package node

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/upgrade"
)

func TestConfigureLogging_StructuredJSON(t *testing.T) {
	prev := slog.Default()
	defer slog.SetDefault(prev)

	var buf bytes.Buffer
	if err := ConfigureLoggingWithWriter("warn", &buf); err != nil {
		t.Fatalf("ConfigureLoggingWithWriter: %v", err)
	}

	slog.Info("filtered-info-message", "step", 1)
	slog.Warn("structured-warn-message", "component", "node")

	out := strings.TrimSpace(buf.String())
	if strings.Contains(out, "filtered-info-message") {
		t.Fatalf("expected info log to be filtered at warn level, got: %s", out)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(out), &entry); err != nil {
		t.Fatalf("expected valid JSON log line, got %q: %v", out, err)
	}
	if entry["msg"] != "structured-warn-message" || entry["level"] != "WARN" || entry["component"] != "node" {
		t.Fatalf("unexpected structured log fields: %#v", entry)
	}

	if err := ConfigureLoggingWithWriter("not-a-valid-level", &buf); err == nil {
		t.Fatal("expected error for invalid log level")
	}
}

func TestNode_GracefulShutdownAndUpgradeQuorum(t *testing.T) {
	v1, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	v2, _ := crypto.NewWallet()
	v3, _ := crypto.NewWallet()
	v4, _ := crypto.NewWallet()
	outsider, _ := crypto.NewWallet()

	dir4 := t.TempDir()
	ksPath := filepath.Join(dir4, "keystore.json")
	if err := keystore.Encrypt(ksPath, "test-pass-123", v1); err != nil {
		t.Fatalf("Encrypt keystore: %v", err)
	}

	cfg4 := config.Default()
	cfg4.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg4.Node.DataDir = dir4
	cfg4.Node.MinerEnabled = false
	cfg4.RPC.Enabled = false
	cfg4.Metrics.Enabled = false
	cfg4.P2P.ListenAddr = "127.0.0.1:0"
	cfg4.Chain.Validators = []string{
		crypto.AddressToHex(v1.Address),
		crypto.AddressToHex(v2.Address),
		crypto.AddressToHex(v3.Address),
		crypto.AddressToHex(v4.Address),
	}
	cfg4.Chain.ValidatorPublicKeys = map[string]string{
		crypto.AddressToHex(v1.Address): hex.EncodeToString(v1.PublicKey),
		crypto.AddressToHex(v2.Address): hex.EncodeToString(v2.PublicKey),
		crypto.AddressToHex(v3.Address): hex.EncodeToString(v3.PublicKey),
		crypto.AddressToHex(v4.Address): hex.EncodeToString(v4.PublicKey),
	}

	n4, err := New(cfg4, "test-pass-123")
	if err != nil {
		t.Fatalf("New 4-validator node: %v", err)
	}
	defer n4.shutdown()

	// Single vote out of 4 validators must NOT reach upgrade quorum (>2/3 requires 3 votes).
	p1 := &upgrade.Proposal{
		TargetVersion: upgrade.Version{Major: 2, Minor: 0, Patch: 0},
		TargetHeight:  100,
		Proposer:      v1.Address,
		PublicKey:     v1.PublicKey,
	}
	if err := p1.Sign(v1.PrivateKey); err != nil {
		t.Fatal(err)
	}
	quorum, err := n4.upgradeMgr.AddProposal(p1)
	if err != nil || quorum {
		t.Fatalf("1/4 validator vote should not achieve quorum: quorum=%v err=%v", quorum, err)
	}

	// Non-validator outsider vote must be rejected.
	pOut := &upgrade.Proposal{
		TargetVersion: upgrade.Version{Major: 2, Minor: 0, Patch: 0},
		TargetHeight:  100,
		Proposer:      outsider.Address,
		PublicKey:     outsider.PublicKey,
	}
	if err := pOut.Sign(outsider.PrivateKey); err != nil {
		t.Fatal(err)
	}
	if _, err := n4.upgradeMgr.AddProposal(pOut); !errors.Is(err, upgrade.ErrUnauthorizedProposer) {
		t.Fatalf("expected ErrUnauthorizedProposer for outsider vote, got: %v", err)
	}

	// Graceful shutdown test with active miner, RPC, and metrics servers.
	cfgSingle := config.Default()
	cfgSingle.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfgSingle.Node.DataDir = t.TempDir()
	cfgSingle.Node.MinerEnabled = true
	cfgSingle.RPC.Enabled = true
	cfgSingle.RPC.ListenAddr = "127.0.0.1:0"
	cfgSingle.Metrics.Enabled = true
	cfgSingle.Metrics.ListenAddr = "127.0.0.1:0"
	cfgSingle.P2P.ListenAddr = "127.0.0.1:0"

	n, err := New(cfgSingle, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		n.Start(ctx)
		close(done)
	}()

	time.Sleep(150 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("Node.Start did not finish graceful shutdown within 6s")
	}

	// Second shutdown call must be strictly idempotent.
	n.shutdown()
}
