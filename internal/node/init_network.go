package node

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/rpc"
	"github.com/oenexa/oenexa/internal/state"
	chainsync "github.com/oenexa/oenexa/internal/sync"
	"github.com/oenexa/oenexa/internal/upgrade"
)

func (n *Node) resolveValidatorPubKeys() (map[string][]byte, error) {
	pubKeyMap := make(map[string][]byte, len(n.cfg.Chain.ValidatorPublicKeys))
	for addrStr, pkHex := range n.cfg.Chain.ValidatorPublicKeys {
		addr, err := crypto.HexToAddress(addrStr)
		if err != nil {
			return nil, fmt.Errorf("invalid validator_public_keys address %q: %w", addrStr, err)
		}
		cleanHex := strings.TrimPrefix(strings.TrimPrefix(pkHex, "0x"), "0X")
		pkBytes, err := hex.DecodeString(cleanHex)
		if err != nil || len(pkBytes) != crypto.PublicKeySize {
			return nil, fmt.Errorf("invalid ML-DSA-65 public key for validator %s", addrStr)
		}
		if crypto.DeriveAddress(pkBytes) != addr {
			return nil, fmt.Errorf("validator_public_keys mismatch: key does not derive address %s", addrStr)
		}
		pubKeyMap[crypto.ToHex(addr)] = pkBytes
	}
	return pubKeyMap, nil
}

func (n *Node) buildValidatorSet(initialValidators [][crypto.AddressSize]byte) (*consensus.ValidatorSet, []*consensus.Validator, error) {
	pubKeyMap, err := n.resolveValidatorPubKeys()
	if err != nil {
		return nil, nil, err
	}

	validators := make([]*consensus.Validator, 0, len(initialValidators))
	for _, addr := range initialValidators {
		val := &consensus.Validator{
			Address:     addr,
			VotingPower: 1,
		}
		if addr == n.wallet.Address {
			val.PublicKey = n.wallet.PublicKey
		} else if pk, ok := pubKeyMap[crypto.ToHex(addr)]; ok {
			val.PublicKey = pk
		} else {
			return nil, nil, fmt.Errorf("validator %s missing public key in chain.validator_public_keys", crypto.ToHex(addr))
		}
		validators = append(validators, val)
	}

	vs, err := consensus.NewValidatorSet(validators)
	if err != nil {
		return nil, nil, fmt.Errorf("init validator set: %w", err)
	}
	return vs, validators, nil
}

func (n *Node) initUpgrade(validators []*consensus.Validator) error {
	valAllowed := make(map[[crypto.AddressSize]byte]bool, len(validators))
	for _, v := range validators {
		valAllowed[v.Address] = true
	}

	var trustedRelKeys [][]byte
	for _, pkHex := range n.cfg.Upgrade.TrustedReleasePubKeys {
		clean := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(pkHex), "0x"), "0X")
		pk, err := hex.DecodeString(clean)
		if err != nil || len(pk) != crypto.PublicKeySize {
			return fmt.Errorf("invalid upgrade.trusted_release_pubkeys entry")
		}
		trustedRelKeys = append(trustedRelKeys, pk)
	}

	scheduler := upgrade.NewScheduler(len(validators), func(p *upgrade.Proposal) {
		n.upgradeMgr.OnUpgradeReady(p)
	})
	scheduler.SetMinActivationDelay(n.cfg.Upgrade.MinActivationDelay)
	scheduler.SetValidatorChecker(func(addr [crypto.AddressSize]byte) bool {
		return valAllowed[addr]
	})

	n.upgradeMgr = upgrade.NewManager(upgrade.Config{
		ReleaseURL:            n.cfg.Upgrade.ReleaseURL,
		CheckInterval:         n.cfg.Upgrade.CheckInterval.Duration,
		AutoApply:             n.cfg.Upgrade.AutoApply,
		TrustedReleasePubKeys: trustedRelKeys,
		RequireSignedReleases: n.cfg.Upgrade.AutoApply,
		PreApplyHook:          n.closeForUpgrade,
		Disabled:              n.cfg.Upgrade.Disabled,
	}, scheduler)
	return nil
}

func (n *Node) initConsensus(chain []*core.Block, vs *consensus.ValidatorSet, chainID uint64) error {
	hwmPath := resolveDataPath(n.cfg.Node.DataDir, "validator_hwm.json")
	signer, err := consensus.OpenPersistentLocalSigner(n.wallet.Address, n.wallet.PublicKey, n.wallet.PrivateKey, hwmPath)
	if err != nil {
		return fmt.Errorf("open persistent validator signer: %w", err)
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
		return nil
	}

	// Re-inject persisted blocks into the consensus engine sliding window.
	for i := 1; i < len(chain); i++ {
		if chain[i] != nil {
			n.engine.InjectBlock(chain[i])
		}
	}
	return nil
}

func (n *Node) initP2PAndSync(vs *consensus.ValidatorSet, chainID uint64) {
	listenAddr := n.cfg.P2P.ListenAddr
	if listenAddr == "" {
		listenAddr = "0.0.0.0:8765"
	}
	listenPort := 8765
	if parts := strings.Split(listenAddr, ":"); len(parts) == 2 {
		if p, err := strconv.Atoi(parts[1]); err == nil {
			listenPort = p
		}
	}

	identity := p2p.NewIdentity(n.wallet.PublicKey, n.wallet.PrivateKey, listenAddr)
	p2pNode, p2pErr := p2p.NewNode(identity, listenPort)
	if p2pErr != nil {
		log.Printf("[node] P2P init failed (single-node mode): %v", p2pErr)
		return
	}

	n.p2pNode = p2pNode
	n.p2pNode.SetChainID(chainID)
	n.wireP2PCallbacks(vs)

	n.syncer = chainsync.New(n.engine, n.st, n.blockStore, n.p2pNode, n.execVM, n.wallet.PublicKey)
	n.syncer.SetChainID(chainID)
	n.syncer.SetValidatorSet(vs)
	n.syncer.SetMempool(n.pool)
	n.syncer.SetStateStore(n.stateStore)
}

func (n *Node) wireP2PCallbacks(vs *consensus.ValidatorSet) {
	if n.engine != nil {
		n.engine.OnVoteBroadcast = func(v *consensus.Vote) {
			if data, err := json.Marshal(v); err == nil {
				_ = n.p2pNode.BroadcastVote(context.Background(), data)
			}
		}
		n.engine.OnBlockBroadcast = func(blk *core.Block) {
			_ = n.p2pNode.BroadcastBlock(context.Background(), blk)
		}
	}

	n.p2pNode.OnTxReceived = func(_ peer.ID, tx *core.Transaction) error {
		if n.st != nil && n.engine != nil {
			var baseFee uint64
			if h := n.engine.Height(); h > 0 {
				if tip := n.engine.BlockByHeight(h - 1); tip != nil {
					baseFee = tip.Header.BaseFee
				}
			}
			if err := n.pool.ValidateTxStateForPool(tx, n.st, baseFee); err != nil {
				return err
			}
		}
		return n.pool.Add(tx)
	}

	n.p2pNode.OnBlockReceived = func(pid peer.ID, blk *core.Block) error {
		if blk == nil {
			return errors.New("nil block")
		}
		if blk.Header.Height == math.MaxUint64 {
			return errors.New("block height overflow")
		}
		if n.engine != nil {
			curH := n.engine.Height()
			if blk.Header.Height < curH {
				if existing := n.engine.BlockByHeight(blk.Header.Height); existing != nil && existing.Hash == blk.Hash {
					if n.syncer != nil {
						n.syncer.ObservePeerHeight(pid.String(), blk.Header.Height+1)
					}
					return nil
				}
			} else if blk.Header.Height > curH {
				if vs != nil {
					val := vs.Get(blk.Header.ValidatorAddr)
					if val == nil || blk.VerifyValidatorSig(val.PublicKey) != nil {
						return errors.New("unverified future block signature")
					}
				}
				if n.syncer != nil {
					n.syncer.ObservePeerHeight(pid.String(), blk.Header.Height+1)
				}
				// Keep the block eligible for a retry after catch-up: treating it
				// as accepted here would mark it seen and permanently drop it.
				return p2p.ErrBlockDeferred
			}
			err := n.engine.ProcessProposal(blk)
			if err == nil || errors.Is(err, consensus.ErrWrongRoundProposer) {
				if n.syncer != nil {
					n.syncer.ObservePeerHeight(pid.String(), blk.Header.Height+1)
				}
			}
			if errors.Is(err, consensus.ErrWrongRoundProposer) {
				return p2p.ErrBlockDeferred
			}
			return err
		}
		return nil
	}

	n.p2pNode.OnVoteValidated = func(pid peer.ID, data []byte) error {
		if n.engine != nil {
			var v consensus.Vote
			if err := json.Unmarshal(data, &v); err != nil {
				return err
			}
			if err := n.engine.ProcessVote(&v); err != nil {
				return err
			}
			if n.syncer != nil && v.Height > n.engine.Height() {
				n.syncer.ObservePeerHeight(pid.String(), v.Height)
			}
			return nil
		}
		return nil
	}

	syncResponder := func(req p2p.SyncReq) p2p.SyncRes {
		const maxSyncRespBlocks = 128
		count := req.MaxCount
		if count == 0 || count > maxSyncRespBlocks {
			count = maxSyncRespBlocks
		}
		var blocks []*core.Block
		for i := uint32(0); i < count; i++ {
			blk, err := n.blockStore.GetBlockByHeight(req.FromHeight + uint64(i))
			if err != nil || blk == nil {
				break
			}
			blocks = append(blocks, blk)
		}
		return p2p.SyncRes{Blocks: blocks}
	}
	n.p2pNode.SetSyncResponder(syncResponder)
	n.p2pNode.OnSyncReq = func(req p2p.SyncReq) {
		res := syncResponder(req)
		if len(res.Blocks) > 0 {
			_ = n.p2pNode.BroadcastSyncRes(context.Background(), res)
		}
	}
	n.p2pNode.OnSyncRes = func(res p2p.SyncRes) {
		if n.syncer != nil {
			n.syncer.ApplyBlocks(res.Blocks)
		}
	}
}

func (n *Node) initRPC(chainID uint64) {
	if !n.cfg.RPC.Enabled {
		return
	}
	var peersFn func() int
	if n.p2pNode != nil {
		peersFn = n.p2pNode.PeerCount
	}
	api := rpc.NewAPI(n.engine, n.st, n.pool, n.execVM, peersFn, upgrade.Current().String())
	api.SetChainID(chainID)
	api.SetBlockStore(n.blockStore)

	netName := "mainnet"
	if n.cfg.Chain.NetworkID == 2 {
		netName = "testnet"
	}
	api.SetNetworkName(netName)

	if n.p2pNode != nil {
		api.SetBroadcastTx(func(tx *core.Transaction) {
			_ = n.p2pNode.BroadcastTx(context.Background(), tx)
		})
	}

	n.rpcServer = rpc.NewServer(
		n.cfg.RPC.ListenAddr, api,
		n.cfg.RPC.ReadTimeout.Duration,
		n.cfg.RPC.WriteTimeout.Duration,
	)
	n.rpcServer.SetNetworkName(netName)
	if n.cfg.RPC.AuthToken != "" {
		n.rpcServer.SetAuthToken(n.cfg.RPC.AuthToken)
	}
	n.rpcServer.SetReadinessFn(func() bool {
		return n.engine != nil && n.engine.Height() > 0 && n.blockDB != nil && n.stateDB != nil
	})
	corsOrigins := n.cfg.RPC.CORSOrigins
	if len(corsOrigins) == 0 {
		corsOrigins = []string{"http://localhost:3000", "http://127.0.0.1:3000"}
	}
	n.rpcServer.SetCORSAllowedOrigins(corsOrigins)
}
