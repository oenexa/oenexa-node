package node

import (
	"log"

	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/zk"
)

// initZK attaches the strict Groth16 BN254 shielded circuit verifier when explicitly
// enabled via config and backed by valid (optionally SHA-3-256 pinned) VerifyingKeys.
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
	n.st.SetShieldedVerifier(state.NewStrictShieldedVerifier(zk.NewShieldedZKVerifier(vks)))
	log.Printf("[zk] strict Groth16 BN254 shielded verifier enabled (vk_sha3=%s)", digestHex[:16])
	return nil
}
