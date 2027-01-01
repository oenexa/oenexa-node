package node

import (
	"fmt"
	"log"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/state"
)

func (n *Node) initConsensus(chain []*core.Block, vs *consensus.ValidatorSet, chainID uint64) error {
	hwmPath := resolveDataPath(n.cfg.Node.DataDir, "validator_hwm.json")
	var signer consensus.ValidatorSigner
	if n.cfg.KMS.Enabled {
		signFn, err := consensus.NewHTTPKMSSignerFn(consensus.KMSClientConfig{
			Endpoint:  n.cfg.KMS.Endpoint,
			KeyURI:    n.cfg.KMS.KeyURI,
			AuthToken: n.cfg.KMS.AuthToken,
			TLSCACert: n.cfg.KMS.TLSCACert,
			TLSCert:   n.cfg.KMS.TLSCert,
			TLSKey:    n.cfg.KMS.TLSKey,
			Timeout:   n.cfg.KMS.Timeout.Duration,
		})
		if err != nil {
			return fmt.Errorf("init remote kms signer: %w", err)
		}
		kmsSigner, err := consensus.OpenPersistentKMSSigner(
			n.wallet.Address, n.wallet.PublicKey, n.cfg.KMS.KeyURI, hwmPath, signFn,
		)
		if err != nil {
			return fmt.Errorf("open persistent kms validator signer: %w", err)
		}
		signer = kmsSigner
		log.Printf("[consensus] validator hardware/KMS signer enabled (key_uri=%s)", n.cfg.KMS.KeyURI)
	} else {
		localSigner, err := consensus.OpenPersistentLocalSigner(
			n.wallet.Address, n.wallet.PublicKey, n.wallet.PrivateKey, hwmPath,
		)
		if err != nil {
			return fmt.Errorf("open persistent validator signer: %w", err)
		}
		signer = localSigner
	}

	n.delegationMgr = consensus.NewDelegationManager(vs, 0)

	if n.stateStore != nil {
		rawSnap, err := n.stateStore.LoadConsensusSnapshot()
		if err != nil {
			return fmt.Errorf("load consensus snapshot: %w", err)
		}
		if len(rawSnap) > 0 {
			if n.approval != nil {
				if err := n.checkSnapshotRoster(rawSnap, chain[len(chain)-1].Header.Height); err != nil {
					return err
				}
			}
			if err := consensus.ApplyConsensusSnapshot(rawSnap, vs, n.delegationMgr); err != nil {
				return fmt.Errorf("restore consensus snapshot: %w", err)
			}
			log.Printf("[consensus] restored validator powers & delegation pools (synced height=%d)",
				n.delegationMgr.LastAppliedHeight())
		}
	}

	n.engine = consensus.NewEngineWithSigner(
		signer, vs, n.st, n.pool, chain[0], n.execVM, n.upgradeMgr,
	)
	n.pool.SetChainID(chainID)
	n.engine.SetChainID(chainID)
	n.engine.SetBlockLoaders(n.blockStore.GetBlockByHeight, n.blockStore.GetBlock)
	n.engine.OnBlockCommitted = func(blk *core.Block, results []*state.TxResult) error {
		receipts := BuildReceipts(blk, results)
		if n.blockStore != nil {
			if err := n.blockStore.PutBlockWithReceipts(blk, receipts); err != nil {
				return fmt.Errorf("persist committed block %d: %w", blk.Header.Height, err)
			}
		}
		if n.stateStore != nil {
			if err := n.stateStore.SaveState(n.st); err != nil {
				return fmt.Errorf("persist committed state %d: %w", blk.Header.Height, err)
			}
		}
		if n.blockStore != nil {
			if err := n.blockStore.UpdateTip(blk.Header.Height, blk.Hash); err != nil {
				return fmt.Errorf("persist tip %d: %w", blk.Header.Height, err)
			}
		}
		if n.delegationMgr != nil {
			n.delegationMgr.ApplyCommittedBlock(blk, results, consensus.DefaultEpochBlocks)
		}
		if err := n.persistConsensusSnapshot(vs); err != nil {
			return err
		}
		return nil
	}

	lastSynced := n.delegationMgr.LastAppliedHeight()
	for i := 1; i < len(chain); i++ {
		if chain[i] == nil {
			continue
		}
		n.engine.InjectBlock(chain[i])
		if chain[i].Header.Height > lastSynced {
			n.delegationMgr.ApplyCommittedBlock(chain[i], nil, consensus.DefaultEpochBlocks)
		}
	}
	if n.delegationMgr.LastAppliedHeight() > lastSynced {
		if err := n.persistConsensusSnapshot(vs); err != nil {
			return fmt.Errorf("persist rehydrated consensus snapshot: %w", err)
		}
	}
	return nil
}

func (n *Node) persistConsensusSnapshot(vs *consensus.ValidatorSet) error {
	if n.stateStore == nil {
		return nil
	}
	raw, err := consensus.MarshalConsensusSnapshot(vs, n.delegationMgr)
	if err != nil {
		return fmt.Errorf("marshal consensus snapshot: %w", err)
	}
	if err := n.stateStore.SaveConsensusSnapshot(raw); err != nil {
		return fmt.Errorf("persist consensus snapshot: %w", err)
	}
	return nil
}
