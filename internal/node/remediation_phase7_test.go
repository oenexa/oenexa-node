package node

import (
	"context"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/shielded"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/zk"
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
	cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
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

func TestPhase7_NodeZKConfigFailClosedAndPinnedStartup(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pw := "phase7-zk-node-pass"
	if err := keystore.Encrypt(resolveDataPath(dir, "keystore.json"), pw, w); err != nil {
		t.Fatal(err)
	}

	// 1. Default config keeps shielded pool disabled (fail-closed).
	cfg := config.Default()
	cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg.Node.DataDir = dir
	cfg.Node.KeystoreFile = "keystore.json"
	cfg.P2P.ListenAddr = "127.0.0.1:0"
	cfg.RPC.Enabled = false
	cfg.Upgrade.Disabled = true

	nDisabled, err := New(cfg, pw)
	if err != nil {
		t.Fatalf("node.New fail-closed default failed: %v", err)
	}
	if nDisabled.st.ShieldedVerifier() != nil {
		t.Fatal("expected nil ShieldedVerifier when zk.enabled=false")
	}
	nDisabled.shutdown()

	// 2. Enabling zk with missing key dir or wrong SHA-3-256 pin must fail startup closed.
	keys, err := zk.SetupDevShieldedKeys()
	if err != nil {
		t.Fatalf("SetupDevShieldedKeys: %v", err)
	}
	vkDir := resolveDataPath(dir, "zk-keys")
	if err := keys.VK.SaveDir(vkDir); err != nil {
		t.Fatalf("SaveDir: %v", err)
	}
	digestHex, err := keys.VK.DigestHex()
	if err != nil {
		t.Fatal(err)
	}

	cfgBadPin := config.Default()
	cfgBadPin.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfgBadPin.Node.DataDir = dir
	cfgBadPin.Node.KeystoreFile = "keystore.json"
	cfgBadPin.P2P.ListenAddr = "127.0.0.1:0"
	cfgBadPin.RPC.Enabled = false
	cfgBadPin.Upgrade.Disabled = true
	cfgBadPin.ZK = config.ZKConfig{
		Enabled:          true,
		VerifyingKeyDir:  "zk-keys",
		VerifyingKeySHA3: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	if _, err := New(cfgBadPin, pw); err == nil {
		t.Fatal("expected node.New to reject wrong zk.verifying_key_sha3 digest")
	}

	// 3. Valid pinned VKs attach Groth16 verifier and process a shielded proof on StateDB.
	cfgGood := *cfgBadPin
	cfgGood.ZK.VerifyingKeySHA3 = digestHex
	nActive, err := New(&cfgGood, pw)
	if err != nil {
		t.Fatalf("node.New with valid pinned ZK keys failed: %v", err)
	}
	defer nActive.shutdown()

	if nActive.st.ShieldedVerifier() == nil {
		t.Fatal("expected active ShieldedVerifier when zk.enabled=true")
	}
	nActive.st.SetAccount(w.Address, &state.Account{Balance: 100_000, Nonce: 0})
	sk, _ := zk.SecretScalarFromBytes(w.PrivateKey)
	ownerHash, _ := zk.OwnerHashFromSpendingKey(sk)
	rho, _ := zk.RandomCanonicalScalar()
	rcm, _ := zk.RandomCanonicalScalar()
	cm, proof, err := zk.ProveShield(keys, 500, w.Address, core.ChainID, ownerHash, rho, rcm)
	if err != nil {
		t.Fatalf("ProveShield: %v", err)
	}
	data, _ := shielded.EncodeShieldData(cm, 500, proof)
	tx := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShield,
		Nonce: 0, From: w.Address, Amount: 500,
		GasLimit: core.GasShield, GasPrice: core.MinGasPrice,
		PublicKey: w.PublicKey, Data: data,
	}
	_ = tx.Sign(w.PrivateKey)
	if err := nActive.pool.ValidateTxStateForPool(tx, nActive.st, core.MinBaseFee); err != nil {
		t.Fatalf("node mempool rejected valid Groth16 TxShield: %v", err)
	}
}
