package node

import (
	"context"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
)

func TestPhase7_NodeDHTIntegrationStartAndShutdown(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pw := "phase7-dht-node-pass"
	if err := keystore.Encrypt(resolveDataPath(dir, "keystore.json"), pw, w); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Node.DataDir = dir
	cfg.Node.KeystoreFile = "keystore.json"
	cfg.Node.MinerEnabled = false
	cfg.P2P.ListenAddr = "127.0.0.1:0"
	cfg.P2P.EnableDHT = true
	cfg.P2P.DHTMode = "server"
	cfg.P2P.DHTProtocolPrefix = "/oenexa"
	// Confirm plain host:port placeholders are ignored gracefully by DHT multiaddr seeding.
	cfg.P2P.BootstrapPeers = []string{"seed.oenexa.io:8765"}
	cfg.RPC.Enabled = false
	cfg.Metrics.Enabled = false
	cfg.Upgrade.Disabled = true

	n, err := New(cfg, pw)
	if err != nil {
		t.Fatalf("node.New with DHT failed: %v", err)
	}
	if n.p2pNode == nil || !n.p2pNode.DHTEnabled() {
		t.Fatal("expected Node.p2pNode.DHTEnabled() == true")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.Start(ctx)
	}()

	time.Sleep(250 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for DHT-enabled node shutdown")
	}
}
