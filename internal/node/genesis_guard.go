package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/genesis"
	"github.com/oenexa/oenexa/internal/storage"
)

const genesisMarker = "onxc:mainnet:genesis:v1"

// prepareGenesis runs before opening wallets or databases. Never infer mainnet
// validators from a local identity or a second, unsigned roster.
func (n *Node) prepareGenesis() error {
	c := n.cfg.Chain
	if c.NetworkID == 0 {
		return errors.New("explicit network ID required")
	}
	if c.NetworkID != core.ChainID {
		if c.GenesisManifest != "" || c.GenesisDigest != "" || len(c.GenesisSigners) > 0 {
			return errors.New("mainnet approval configured on another network")
		}
		return nil
	}
	approval, err := genesis.Verify(c)
	if err != nil {
		return fmt.Errorf("verify mainnet genesis: %w", err)
	}
	n.approval = approval
	c.ValidatorPublicKeys = make(map[string]string)
	for _, v := range approval.Config.Validators {
		id := crypto.ToHex(v.Address)
		c.Validators = append(c.Validators, id)
		c.ValidatorPublicKeys[id] = hex.EncodeToString(v.PublicKey)
	}
	local := *n.cfg
	local.Chain = c
	n.cfg = &local
	return nil
}

func (n *Node) checkSigner() error {
	if n.approval == nil || !n.cfg.Node.MinerEnabled {
		return nil
	}
	for _, v := range n.approval.Config.Validators {
		if n.wallet.Address == v.Address && bytes.Equal(n.wallet.PublicKey, v.PublicKey) {
			return nil
		}
	}
	return errors.New("signing identity is absent from genesis roster")
}

// Guard both stores before migrations. A missing tip never authorizes reuse of
// an interrupted, unbound or previously populated mainnet database.
func (n *Node) checkGenesisStores() error {
	hasTip, err := n.blockStore.HasTip()
	if err != nil {
		return err
	}
	for _, db := range []*storage.DB{n.blockDB, n.stateDB} {
		pin, err := db.Get([]byte(genesisMarker))
		if err != nil {
			return err
		}
		switch {
		case n.approval == nil:
			if pin != nil {
				return errors.New("mainnet data cannot be opened on another network")
			}
		case hasTip:
			if !bytes.Equal(pin, n.approval.Digest[:]) {
				return errors.New("missing or mismatched persisted genesis digest")
			}
		default:
			if err := db.IterPrefix(nil, func([]byte, []byte) error { return errors.New("refusing nonempty mainnet store without tip") }); err != nil {
				return err
			}
		}
	}
	if n.approval != nil && hasTip {
		disk, err := n.blockStore.GetBlockByHeight(0)
		if err != nil {
			return fmt.Errorf("read mainnet genesis: %w", err)
		}
		expected := n.approval.Config.Build()
		if disk.Hash != expected.Hash || disk.ComputeHash() != expected.Hash || len(disk.Txs) != 0 ||
			len(disk.CommitVotes) != 0 || len(disk.Signature) != 0 || len(disk.Evidence) != 0 {
			return errors.New("persisted mainnet genesis differs from approval")
		}
	}
	return nil
}

func (n *Node) pinGenesis() error {
	if n.approval == nil {
		return nil
	}
	for _, db := range []*storage.DB{n.blockDB, n.stateDB} {
		if err := db.PutSync([]byte(genesisMarker), n.approval.Digest[:]); err != nil {
			return fmt.Errorf("pin genesis: %w", err)
		}
	}
	return nil
}

func (n *Node) verifyMainnetTip() error {
	if n.approval == nil {
		return nil
	}
	height, hash, err := n.blockStore.GetTip()
	if err != nil {
		return err
	}
	block, err := n.blockStore.GetBlockByHeight(height)
	if err != nil {
		return err
	}
	if block.Hash != hash || block.ComputeHash() != hash || block.Header.Height != height || block.Header.StateRoot != n.st.PreviewRoot() {
		return errors.New("mainnet tip or state mismatch")
	}
	if height == 0 {
		for addr, balance := range n.approval.Config.Allocations {
			if n.st.GetBalance(addr) != balance {
				return errors.New("incorrect genesis reserve balance")
			}
		}
	}
	slog.Info("mainnet_genesis_verified", "digest", crypto.ToHex(n.approval.Digest), "validators", len(n.approval.Config.Validators), "tip", height)
	return nil
}

// Power may change through delegation and slashing after genesis, but snapshots
// cannot introduce another roster or override initial power at height zero.
func (n *Node) checkSnapshotRoster(data []byte, tip uint64) error {
	var snap consensus.ConsensusSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	powers := snap.ValidatorSet.Powers
	if tip == 0 || len(powers) != len(n.approval.Config.Validators) {
		return errors.New("unexpected mainnet validator snapshot")
	}
	for _, v := range n.approval.Config.Validators {
		if _, ok := powers[crypto.ToHex(v.Address)]; !ok {
			return errors.New("unexpected validator in consensus snapshot")
		}
	}
	return nil
}
