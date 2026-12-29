package config

import (
	"errors"
	"fmt"
	"strings"

	"github.com/libp2p/go-libp2p/core/peer"
)

// Validate checks production-critical invariants across chain, P2P, RPC, storage, and ZK settings.
// In particular, it rejects placeholder host:port bootstrap peers lacking libp2p /p2p/<PeerID>
// identities and enforces the fail-closed mainnet ZK audit manifest gate.
func (c *Config) Validate() error {
	if c == nil {
		return errors.New("config: nil configuration")
	}
	if c.Chain.NetworkID == 0 {
		return errors.New("config: chain.network_id must be > 0")
	}
	if c.P2P.MaxPeers < 0 {
		return fmt.Errorf("config: p2p.max_peers %d cannot be negative", c.P2P.MaxPeers)
	}
	for i, raw := range c.P2P.BootstrapPeers {
		if err := ValidateP2PMultiaddr(raw); err != nil {
			return fmt.Errorf("config: p2p.bootstrap_peers[%d] (%q): %w", i, raw, err)
		}
	}
	for i, raw := range c.P2P.StaticRelays {
		if err := ValidateP2PMultiaddr(raw); err != nil {
			return fmt.Errorf("config: p2p.static_relays[%d] (%q): %w", i, raw, err)
		}
	}
	if (c.RPC.TLSCertFile == "") != (c.RPC.TLSKeyFile == "") {
		return errors.New("config: rpc.tls_cert_file and rpc.tls_key_file must both be set or both empty")
	}
	mode := strings.ToLower(strings.TrimSpace(c.Storage.PruningMode))
	if mode != "" && mode != "archive" && mode != "pruned" {
		return fmt.Errorf("config: unsupported storage.pruning_mode %q (want archive or pruned)", c.Storage.PruningMode)
	}
	if mode == "pruned" && c.Storage.RetainBlocks == 0 {
		return errors.New("config: storage.retain_blocks must be > 0 when storage.pruning_mode is \"pruned\"")
	}
	if c.Chain.NetworkID == 2 {
		if err := c.validateTestnetIsolation(); err != nil {
			return err
		}
	}
	if c.ZK.Enabled && c.Chain.NetworkID == 1 {
		if !c.ZK.RequireAuditManifest {
			return errors.New("config: mainnet [zk] enabled=true requires require_audit_manifest=true")
		}
		if len(c.ZK.TrustedAuditPubKeys) == 0 {
			return errors.New("config: mainnet [zk] enabled=true requires at least one trusted_audit_pubkeys entry")
		}
	}
	return nil
}

// validateTestnetIsolation enforces runtime resource limits and production-isolation
// invariants whenever chain.network_id == 2 (testnet).
func (c *Config) validateTestnetIsolation() error {
	if strings.TrimSpace(c.Node.DataDir) == "~/.onxc" {
		return errors.New("config: testnet node.data_dir must not reuse mainnet default \"~/.onxc\"")
	}
	if strings.TrimSpace(c.P2P.DHTProtocolPrefix) == "/oenexa" {
		return errors.New("config: testnet p2p.dht_protocol_prefix must be isolated from mainnet \"/oenexa\" (e.g. \"/oenexa-testnet\")")
	}
	if c.P2P.MaxPeers == 0 || c.P2P.MaxPeers > 50 {
		return fmt.Errorf("config: testnet p2p.max_peers %d must be between 1 and 50", c.P2P.MaxPeers)
	}
	if c.Upgrade.AutoApply {
		return errors.New("config: testnet upgrade.auto_apply must remain false")
	}
	return nil
}

// ValidateP2PMultiaddr ensures raw is a well-formed libp2p multiaddr carrying a valid
// peer identity (/p2p/<PeerID>) rather than a placeholder host:port string.
func ValidateP2PMultiaddr(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("empty multiaddr")
	}
	if !strings.HasPrefix(trimmed, "/") {
		return errors.New("must be a libp2p multiaddr starting with '/' and ending with '/p2p/<PeerID>' (placeholder host:port strings are rejected)")
	}
	info, err := peer.AddrInfoFromString(trimmed)
	if err != nil {
		return fmt.Errorf("invalid libp2p multiaddr: %w", err)
	}
	if info.ID == "" || len(info.Addrs) == 0 {
		return errors.New("multiaddr must contain both a transport address and /p2p/<PeerID>")
	}
	return nil
}
