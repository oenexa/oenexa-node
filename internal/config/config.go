// Package config provides TOML-based configuration for the ONXC sovereign node.
package config

import (
	"fmt"
	"os"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is the root configuration structure; maps directly to a TOML file.
type Config struct {
	Chain   ChainConfig   `toml:"chain"`
	Node    NodeConfig    `toml:"node"`
	P2P     P2PConfig     `toml:"p2p"`
	RPC     RPCConfig     `toml:"rpc"`
	Storage StorageConfig `toml:"storage"`
	Metrics MetricsConfig `toml:"metrics"`
	Upgrade UpgradeConfig `toml:"upgrade"`
	KMS     KMSConfig     `toml:"kms"`
	ZK      ZKConfig      `toml:"zk"`
}

// ChainConfig holds chain-identity settings (cannot be changed after genesis).
type ChainConfig struct {
	GenesisManifest string   `toml:"genesis_manifest"`
	GenesisDigest   string   `toml:"genesis_digest"`
	GenesisSigners  []string `toml:"genesis_signers"`
	// NetworkID distinguishes mainnet (1) from testnet (2) etc.
	NetworkID uint32 `toml:"network_id"`
	// Name is a human-readable label displayed in logs.
	Name string `toml:"name"`
	// Validators is a list of initial PBFT validator addresses (hex strings)
	Validators []string `toml:"validators"`
	// ValidatorPublicKeys maps validator hex addresses (or 0x-prefixed) to ML-DSA-65 public keys (hex strings).
	ValidatorPublicKeys map[string]string `toml:"validator_public_keys"`
}

// NodeConfig holds validator and key-management settings.
type NodeConfig struct {
	// DataDir is the root directory for all persistent data.
	DataDir string `toml:"data_dir"`
	// KeystoreFile is the path to the encrypted wallet file.
	// Relative paths are resolved against DataDir.
	KeystoreFile string `toml:"keystore_file"`
	// MinerEnabled enables or disables block production.
	MinerEnabled bool `toml:"miner_enabled"`
	// LogLevel controls logging verbosity: "debug", "info", "warn", "error".
	LogLevel string `toml:"log_level"`
}

// P2PConfig controls the libp2p / TCP networking layer.
type P2PConfig struct {
	// ListenAddr is the TCP address the node listens on, e.g. "0.0.0.0:8765".
	ListenAddr string `toml:"listen_addr"`
	// ExternalAddr is the externally reachable address announced to peers.
	// Leave empty to derive from ListenAddr.
	ExternalAddr string `toml:"external_addr"`
	// BootstrapPeers is a list of initial peers to dial on startup.
	BootstrapPeers []string `toml:"bootstrap_peers"`
	// MaxPeers is the upper bound on simultaneous peer connections.
	MaxPeers int `toml:"max_peers"`
	// EnableNAT enables UPnP NATPortMap, AutoNAT reachability service, and hole punching on public nodes.
	EnableNAT bool `toml:"enable_nat"`
	// StaticRelays lists multiaddrs of relay peers for AutoRelay behind symmetric NATs.
	StaticRelays []string `toml:"static_relays"`
	// EnableDHT enables optional libp2p Kademlia DHT peer routing alongside PEX/AutoRelay.
	EnableDHT bool `toml:"enable_dht"`
	// DHTMode selects Kademlia role: "auto" (default), "server", "client", or "auto_server".
	DHTMode string `toml:"dht_mode"`
	// DHTProtocolPrefix isolates ONX Network DHT routing tables from other libp2p networks.
	DHTProtocolPrefix string `toml:"dht_protocol_prefix"`
	// DHTRendezvous overrides the discovery rendezvous namespace (defaults to network-scoped ID).
	DHTRendezvous string `toml:"dht_rendezvous"`
}

// RPCConfig configures the JSON-RPC HTTP/HTTPS server.
type RPCConfig struct {
	// Enabled toggles the RPC server.
	Enabled bool `toml:"enabled"`
	// ListenAddr is the HTTP/HTTPS bind address, e.g. "127.0.0.1:8545".
	ListenAddr string `toml:"listen_addr"`
	// AuthToken enables optional HTTP Bearer token authentication for all non-probe RPC/Rosetta routes.
	AuthToken string `toml:"auth_token"`
	// AdminToken enables separate Bearer token authentication for administrative RPC methods.
	AdminToken string `toml:"admin_token"`
	// AdminMethods overrides the default administrative method list protected by AdminToken.
	AdminMethods []string `toml:"admin_methods"`
	// TLSCertFile enables native HTTPS when paired with TLSKeyFile.
	TLSCertFile string `toml:"tls_cert_file"`
	// TLSKeyFile is the PEM private key path paired with TLSCertFile.
	TLSKeyFile string `toml:"tls_key_file"`
	// CORSOrigins is a list of allowed CORS origins.
	CORSOrigins []string `toml:"cors_origins"`
	// CORSOriginsExplicit records whether cors_origins was explicitly configured in TOML
	// so an intentionally empty cors_origins = [] is never replaced with localhost dev origins.
	CORSOriginsExplicit bool `toml:"-"`
	// ReadTimeout is the per-request read deadline.
	ReadTimeout duration `toml:"read_timeout"`
	// WriteTimeout is the per-request write deadline.
	WriteTimeout duration `toml:"write_timeout"`
}

// StorageConfig points to the on-disk databases.
type StorageConfig struct {
	// BlocksDir is the LevelDB directory for block storage.
	BlocksDir string `toml:"blocks_dir"`
	// StateDir is the LevelDB directory for account-state storage.
	StateDir string `toml:"state_dir"`
	// PruningMode selects "archive" (default, keeps all history) or "pruned".
	PruningMode string `toml:"pruning_mode"`
	// RetainBlocks sets how many recent blocks remain on disk in "pruned" mode.
	RetainBlocks uint64 `toml:"retain_blocks"`
	// FastSyncMinGap enables verified state-snapshot catch-up when lagging behind peers (> 0).
	FastSyncMinGap uint64 `toml:"fast_sync_min_gap"`
}

// MetricsConfig controls the Prometheus /metrics endpoint.
type MetricsConfig struct {
	// Enabled toggles the metrics endpoint.
	Enabled bool `toml:"enabled"`
	// ListenAddr is the bind address, e.g. "0.0.0.0:9090".
	ListenAddr string `toml:"listen_addr"`
}

// UpgradeConfig controls the auto-upgrade manager.
type UpgradeConfig struct {
	// ReleaseURL is the GitHub Releases API endpoint for version checks.
	ReleaseURL string `toml:"release_url"`
	// CheckInterval is how frequent the node polls for new releases.
	CheckInterval duration `toml:"check_interval"`
	// AutoApply: if true the node downloads and restarts automatically.
	AutoApply bool `toml:"auto_apply"`
	// TrustedReleasePubKeys lists hex-encoded ML-DSA-65 maintainer public keys
	// allowed to sign downloadable node releases (<DownloadURL>.sig).
	TrustedReleasePubKeys []string `toml:"trusted_release_pubkeys"`
	// MinActivationDelay is the minimum number of blocks between a governance
	// quorum and the scheduled activation height (0 disables the timelock).
	MinActivationDelay uint64 `toml:"min_activation_delay"`
	// Disabled is derived from an explicitly empty release_url in the TOML file.
	Disabled bool `toml:"-"`
}

// KMSConfig configures remote Cloud KMS / HSM hardware validator signing.
type KMSConfig struct {
	Enabled   bool     `toml:"enabled"`
	Endpoint  string   `toml:"endpoint"`
	KeyURI    string   `toml:"key_uri"`
	AuthToken string   `toml:"auth_token"`
	TLSCACert string   `toml:"tls_ca_cert"`
	TLSCert   string   `toml:"tls_cert"`
	TLSKey    string   `toml:"tls_key"`
	Timeout   duration `toml:"timeout"`
}

// ZKConfig configures optional Groth16 BN254 shielded verifying keys.
// Disabled (fail-closed) by default until an audited VerifyingKey ceremony bundle is provisioned.
type ZKConfig struct {
	Enabled              bool     `toml:"enabled"`
	VerifyingKeyDir      string   `toml:"verifying_key_dir"`
	VerifyingKeySHA3     string   `toml:"verifying_key_sha3"`
	RequireAuditManifest bool     `toml:"require_audit_manifest"`
	AuditManifestPath    string   `toml:"audit_manifest_path"`
	TrustedAuditPubKeys  []string `toml:"trusted_audit_pubkeys"`
}

// ─────────────────────────────────────────────────────────────────────────────
// duration is a TOML-friendly time.Duration (stored as a string like "1h").
// ─────────────────────────────────────────────────────────────────────────────

type duration struct{ time.Duration }

func (d *duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

func (d duration) MarshalText() ([]byte, error) {
	return []byte(d.String()), nil
}

// ─────────────────────────────────────────────────────────────────────────────
// Load reads and parses a TOML config file. Missing fields fall back to
// defaults provided by Default().
// ─────────────────────────────────────────────────────────────────────────────

// Load reads a TOML file at a path and merges it over Default().
func Load(path string) (*Config, error) {
	cfg := Default()
	f, err := os.Open(path) // #nosec G304 -- operator-specified config TOML file path
	if err != nil {
		return nil, fmt.Errorf("open config %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	meta, err := toml.NewDecoder(f).Decode(cfg)
	if err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if meta.IsDefined("rpc", "cors_origins") {
		cfg.RPC.CORSOriginsExplicit = true
	}
	// Auto-isolate DHT protocol namespace for testnet configs that omit dht_protocol_prefix
	// (e.g., oenexa-infra private-onxc generated configs with enable_dht=false).
	if cfg.Chain.NetworkID == 2 && !meta.IsDefined("p2p", "dht_protocol_prefix") {
		cfg.P2P.DHTProtocolPrefix = "/oenexa-testnet"
	}
	// An explicitly empty release_url disables polling instead of falling back
	// to the public release endpoint.
	if cfg.Upgrade.ReleaseURL == "" {
		cfg.Upgrade.Disabled = true
	}
	return cfg, nil
}

// Default returns a Config pre-filled with sane production defaults.
func Default() *Config {
	return &Config{
		Chain: ChainConfig{
			NetworkID: 1,
			Name:      "OENEXA Mainnet (ONXC)",
		},
		Node: NodeConfig{
			DataDir:      "~/.onxc",
			KeystoreFile: "keystore.json",
			MinerEnabled: false,
			LogLevel:     "info",
		},
		P2P: P2PConfig{
			ListenAddr:        "0.0.0.0:8765",
			MaxPeers:          25,
			BootstrapPeers:    nil, // Populate with explicit libp2p multiaddrs (/ip4/.../tcp/8765/p2p/<PeerID>)
			EnableDHT:         false,
			DHTMode:           "auto",
			DHTProtocolPrefix: "/oenexa",
		},
		RPC: RPCConfig{
			Enabled:    true,
			ListenAddr: "127.0.0.1:8545",
			CORSOrigins: []string{
				"http://localhost:3000",
				"http://127.0.0.1:3000",
				"http://localhost:5173",
				"http://127.0.0.1:5173",
			},
			ReadTimeout:  duration{30 * time.Second},
			WriteTimeout: duration{30 * time.Second},
		},
		Storage: StorageConfig{
			BlocksDir:      "blocks",
			StateDir:       "state",
			PruningMode:    "archive",
			RetainBlocks:   10_000,
			FastSyncMinGap: 256,
		},
		Metrics: MetricsConfig{
			Enabled:    false,
			ListenAddr: "0.0.0.0:9090",
		},
		Upgrade: UpgradeConfig{
			ReleaseURL:         "https://api.github.com/repos/oenexa/oenexa-node/releases/latest",
			CheckInterval:      duration{time.Hour},
			AutoApply:          false,
			MinActivationDelay: 86_400, // ~48h at 2s/block
		},
	}
}

// TestnetDefault returns config pre-filled for the public testnet, isolated from
// production mainnet ports, data paths, DHT namespace, and release polling.
func TestnetDefault() *Config {
	cfg := Default()
	cfg.Chain.NetworkID = 2
	cfg.Chain.Name = "OENEXA Testnet"
	cfg.Node.DataDir = "~/.onxc-testnet"
	cfg.P2P.ListenAddr = "0.0.0.0:18765"
	cfg.P2P.BootstrapPeers = nil
	cfg.P2P.DHTProtocolPrefix = "/oenexa-testnet"
	cfg.RPC.ListenAddr = "127.0.0.1:18545"
	cfg.Storage.PruningMode = "pruned"
	cfg.Storage.RetainBlocks = 10_000
	cfg.Metrics.ListenAddr = "127.0.0.1:19090"
	cfg.Upgrade.ReleaseURL = ""
	cfg.Upgrade.Disabled = true
	return cfg
}
