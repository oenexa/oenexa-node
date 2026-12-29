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

func TestValidate_TestnetIsolationAndResourceGuards(t *testing.T) {
	mainnet, err := Load(filepath.Join("..", "..", "configs", "mainnet.toml"))
	if err != nil {
		t.Fatalf("Load mainnet.toml: %v", err)
	}
	testnet, err := Load(filepath.Join("..", "..", "configs", "testnet.toml"))
	if err != nil {
		t.Fatalf("Load testnet.toml: %v", err)
	}
	if err := testnet.Validate(); err != nil {
		t.Fatalf("Validate testnet.toml: %v", err)
	}
	if testnet.Chain.NetworkID != 2 || testnet.Chain.NetworkID == mainnet.Chain.NetworkID {
		t.Fatalf("testnet network_id=%d must be 2 and distinct from mainnet=%d", testnet.Chain.NetworkID, mainnet.Chain.NetworkID)
	}
	if testnet.Node.DataDir == mainnet.Node.DataDir {
		t.Fatalf("testnet data_dir %q must not match mainnet", testnet.Node.DataDir)
	}
	if testnet.P2P.ListenAddr == mainnet.P2P.ListenAddr || testnet.RPC.ListenAddr == mainnet.RPC.ListenAddr || testnet.Metrics.ListenAddr == mainnet.Metrics.ListenAddr {
		t.Fatalf("testnet ports must not collide with mainnet (p2p=%s rpc=%s metrics=%s)", testnet.P2P.ListenAddr, testnet.RPC.ListenAddr, testnet.Metrics.ListenAddr)
	}
	if !strings.HasPrefix(testnet.RPC.ListenAddr, "127.0.0.1:") || !strings.HasPrefix(testnet.Metrics.ListenAddr, "127.0.0.1:") {
		t.Fatalf("testnet RPC and metrics must bind to loopback (rpc=%s metrics=%s)", testnet.RPC.ListenAddr, testnet.Metrics.ListenAddr)
	}
	if testnet.P2P.DHTProtocolPrefix == mainnet.P2P.DHTProtocolPrefix {
		t.Fatalf("testnet dht_protocol_prefix %q must be isolated from mainnet", testnet.P2P.DHTProtocolPrefix)
	}
	if testnet.Storage.PruningMode != "pruned" || testnet.Storage.RetainBlocks == 0 {
		t.Fatalf("testnet storage must enforce bounded pruned mode, got mode=%q retain=%d", testnet.Storage.PruningMode, testnet.Storage.RetainBlocks)
	}
	if testnet.ZK.Enabled || testnet.Upgrade.AutoApply {
		t.Fatalf("testnet must keep zk.enabled=false and upgrade.auto_apply=false")
	}

	for _, rel := range []string{
		filepath.Join("..", "..", "configs", "docker-testnet.toml"),
		filepath.Join("..", "..", "deploy", "k8s", "testnet-config.toml"),
	} {
		cfg, loadErr := Load(rel)
		if loadErr != nil {
			t.Fatalf("Load(%s): %v", rel, loadErr)
		}
		if valErr := cfg.Validate(); valErr != nil {
			t.Fatalf("Validate(%s): %v", rel, valErr)
		}
		if cfg.Chain.NetworkID != 2 || cfg.P2P.DHTProtocolPrefix != "/oenexa-testnet" || cfg.Storage.PruningMode != "pruned" || cfg.ZK.Enabled {
			t.Fatalf("%s failed testnet isolation invariants: %+v", rel, cfg)
		}
	}

	defTest := TestnetDefault()
	defMain := Default()
	if err := defTest.Validate(); err != nil {
		t.Fatalf("TestnetDefault().Validate() failed: %v", err)
	}
	if defTest.P2P.ListenAddr == defMain.P2P.ListenAddr || defTest.RPC.ListenAddr == defMain.RPC.ListenAddr || defTest.P2P.DHTProtocolPrefix == defMain.P2P.DHTProtocolPrefix {
		t.Fatalf("TestnetDefault() must stay isolated from Default(): %+v", defTest)
	}
}

func TestValidate_RejectsUnsafeTestnetConfigs(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{
			name:   "mainnet_data_dir",
			mutate: func(c *Config) { c.Node.DataDir = "~/.onxc" },
			want:   "data_dir",
		},
		{
			name:   "mainnet_dht_prefix",
			mutate: func(c *Config) { c.P2P.DHTProtocolPrefix = "/oenexa" },
			want:   "dht_protocol_prefix",
		},
		{
			name:   "unbounded_max_peers",
			mutate: func(c *Config) { c.P2P.MaxPeers = 200 },
			want:   "max_peers",
		},
		{
			name:   "zero_max_peers",
			mutate: func(c *Config) { c.P2P.MaxPeers = 0 },
			want:   "max_peers",
		},
		{
			name:   "pruned_zero_retain",
			mutate: func(c *Config) { c.Storage.PruningMode = "pruned"; c.Storage.RetainBlocks = 0 },
			want:   "retain_blocks",
		},
		{
			name:   "upgrade_auto_apply",
			mutate: func(c *Config) { c.Upgrade.AutoApply = true },
			want:   "auto_apply",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := TestnetDefault()
			tc.mutate(cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got: %v", tc.want, err)
			}
		})
	}
}

func TestLoad_TestnetAutoIsolatesOmittedDHTPrefix(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "private-onxc.toml")
	content := `
[chain]
network_id = 2
name = "OENEXA Private ONXC Testnet"

[node]
data_dir = "/data"
keystore_file = "/keys/keystore.json"

[p2p]
listen_addr = "0.0.0.0:8765"
max_peers = 8
enable_dht = false

[storage]
pruning_mode = "archive"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.P2P.DHTProtocolPrefix != "/oenexa-testnet" {
		t.Fatalf("expected auto-isolated /oenexa-testnet prefix, got %q", cfg.P2P.DHTProtocolPrefix)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected private-onxc style testnet config to pass Validate(): %v", err)
	}
}
