package node

import (
	"log"
	"path/filepath"

	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/zk"
)

// initZK attaches the strict Groth16 BN254 shielded circuit verifier when explicitly
// enabled via config and backed by valid (optionally SHA-3-256 pinned) VerifyingKeys.
// When audit manifest enforcement or trusted_audit_pubkeys are configured, node startup
// also verifies the MPC ceremony manifest and ML-DSA-65 external auditor attestation.
// When disabled, StateDB remains fail-closed (ErrShieldedPoolDisabled).
func (n *Node) initZK() error {
	if n.st == nil || !n.cfg.ZK.Enabled {
		log.Printf("[zk] shielded pool disabled (fail-closed default)")
		return nil
	}
	vkDir := resolveDataPath(n.cfg.Node.DataDir, n.cfg.ZK.VerifyingKeyDir)
	if n.cfg.ZK.VerifyingKeyDir == "" {
		vkDir = ""
	}
	vks, err := zk.LoadShieldedVerifyingKeys(vkDir, n.cfg.ZK.VerifyingKeySHA3)
	if err != nil {
		return err
	}
	digestHex, err := vks.DigestHex()
	if err != nil {
		return err
	}
	if n.cfg.ZK.RequireAuditManifest || n.cfg.ZK.AuditManifestPath != "" || len(n.cfg.ZK.TrustedAuditPubKeys) > 0 {
		manifestPath := filepath.Join(vkDir, zk.DefaultCeremonyManifestFile)
		if n.cfg.ZK.AuditManifestPath != "" {
			manifestPath = resolveDataPath(n.cfg.Node.DataDir, n.cfg.ZK.AuditManifestPath)
		}
		manifest, err := zk.LoadCeremonyManifest(manifestPath)
		if err != nil {
			return err
		}
		err = zk.VerifyCeremonyManifest(manifest, vkDir, zk.CeremonyVerifyOptions{
			ExpectedChainID:      chainIDOrDefault(uint64(n.cfg.Chain.NetworkID)),
			ExpectedBundleVKSHA3: n.cfg.ZK.VerifyingKeySHA3,
			TrustedAuditPubKeys:  n.cfg.ZK.TrustedAuditPubKeys,
			RequireAudit:         n.cfg.ZK.RequireAuditManifest,
		})
		if err != nil {
			return err
		}
		log.Printf("[zk] ceremony manifest verified (auditors=%d, vk_sha3=%s)", len(manifest.AuditAttestations), digestHex[:16])
	} else {
		log.Printf("[zk] WARNING: running with [zk] enabled without require_audit_manifest=true (dev/ceremony-staging mode only)")
	}
	n.st.SetShieldedVerifier(state.NewStrictShieldedVerifier(zk.NewShieldedZKVerifier(vks)))
	log.Printf("[zk] strict Groth16 BN254 shielded verifier enabled (vk_sha3=%s)", digestHex[:16])
	return nil
}
