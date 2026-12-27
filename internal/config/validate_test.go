package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidate_MainnetAndTestnetShippedConfigs(t *testing.T) {
	for _, rel := range []string{
		filepath.Join("..", "..", "configs", "mainnet.toml"),
		filepath.Join("..", "..", "configs", "testnet.toml"),
	} {
		cfg, err := Load(rel)
		if err != nil {
			t.Fatalf("Load(%s): %v", rel, err)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate(%s) failed: %v", rel, err)
		}
	}
	mainnet, err := Load(filepath.Join("..", "..", "configs", "mainnet.toml"))
	if err != nil {
		t.Fatalf("Load mainnet.toml: %v", err)
	}
	if mainnet.Chain.NetworkID != 1 {
		t.Fatalf("mainnet chain.network_id = %d, want 1", mainnet.Chain.NetworkID)
	}
	if mainnet.ZK.Enabled {
		t.Fatal("mainnet [zk] must remain fail-closed (enabled = false)")
	}
}

func TestValidate_RejectsPlaceholderBootstrapPeers(t *testing.T) {
	cfg := Default()
	cfg.P2P.BootstrapPeers = []string{"oenexa-seed1.oenexa.io:8765"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "multiaddr") {
		t.Fatalf("expected multiaddr rejection for host:port placeholder, got: %v", err)
	}

	// Valid libp2p multiaddr with real PeerID format must pass.
	cfg.P2P.BootstrapPeers = []string{
		"/dns4/seed1.oenexa.com/tcp/8765/p2p/12D3KooWDpJ7As7BWAwRMfu1VU2WCqNjvq387JEYKDBj4kx6nXTN",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid libp2p multiaddr to pass, got: %v", err)
	}
}

func TestValidate_MainnetZKFailClosedGate(t *testing.T) {
	cfg := Default()
	cfg.Chain.NetworkID = 1
	cfg.ZK.Enabled = true
	cfg.ZK.RequireAuditManifest = false
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected mainnet [zk] enabled=true without require_audit_manifest=true to fail")
	}

	cfg.ZK.RequireAuditManifest = true
	cfg.ZK.TrustedAuditPubKeys = nil
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected mainnet [zk] enabled=true without trusted_audit_pubkeys to fail")
	}

	cfg.ZK.TrustedAuditPubKeys = []string{"0x" + strings.Repeat("aa", 32)}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected mainnet [zk] with manifest + trusted pubkeys to pass config validation, got: %v", err)
	}
}

func TestLoad_PreservesExplicitEmptyCORSOrigins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "explicit_cors.toml")
	content := `
[chain]
network_id = 1

[rpc]
cors_origins = []
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.RPC.CORSOriginsExplicit {
		t.Fatal("expected CORSOriginsExplicit=true when cors_origins = [] is set in TOML")
	}
	if len(cfg.RPC.CORSOrigins) != 0 {
		t.Fatalf("expected empty CORSOrigins slice to be preserved, got %v", cfg.RPC.CORSOrigins)
	}
}
