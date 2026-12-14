package test_test

import (
	"context"
	"encoding/json"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/storage"
	chainsync "github.com/oenexa/oenexa/internal/sync"
)

type chaosCluster struct {
	t           *testing.T
	valWallets  []*crypto.Wallet
	vs          *consensus.ValidatorSet
	genesisCfg  *core.GenesisConfig
	genesis     *core.Block
	nodeDirs    []string
	nodes       []*clusterNode
	nodeCancels []context.CancelFunc
	chaosWG     sync.WaitGroup
}

func newChaosCluster(
	t *testing.T,
	extraAllocs map[[crypto.AddressSize]byte]uint64,
	blockInterval, roundTimeout time.Duration,
) *chaosCluster {
	t.Helper()

	origSyncInterval := chainsync.SyncInterval
	chainsync.SyncInterval = 250 * time.Millisecond
	t.Cleanup(func() { chainsync.SyncInterval = origSyncInterval })

	valWallets := make([]*crypto.Wallet, 4)
	valAddrs := make([][crypto.AddressSize]byte, 4)
	vals := make([]*consensus.Validator, 4)
	for i := 0; i < 4; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatalf("validator wallet %d: %v", i, err)
		}
		valWallets[i] = w
		valAddrs[i] = w.Address
		vals[i] = &consensus.Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1}
	}

	vs, err := consensus.NewValidatorSet(vals)
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig(valAddrs)
	for addr, bal := range extraAllocs {
		genCfg.Allocations[addr] = bal
	}
	genesis := genCfg.Build()

	cc := &chaosCluster{
		t:           t,
		valWallets:  valWallets,
		vs:          vs,
		genesisCfg:  genCfg,
		genesis:     genesis,
		nodeDirs:    make([]string, 4),
		nodes:       make([]*clusterNode, 4),
		nodeCancels: make([]context.CancelFunc, 4),
	}

	for i := 0; i < 4; i++ {
		cc.nodeDirs[i] = t.TempDir()
		cc.nodes[i] = cc.bootNode(i, blockInterval, roundTimeout)
	}
	t.Cleanup(cc.stop)
	return cc
}

func (cc *chaosCluster) bootNode(idx int, blockInterval, roundTimeout time.Duration) *clusterNode {
	cc.t.Helper()
	cn := startClusterNode(cc.t, cc.nodeDirs[idx], cc.valWallets[idx], true, cc.genesis, cc.genesisCfg.Allocations, cc.vs)
	cn.engine.SetBlockTiming(blockInterval, roundTimeout)
	cn.p2pNode.SetSnapshotResponder(func() ([]byte, error) {
		bundle, err := storage.ExportStateSnapshot(cn.blockStore, cn.stateStore)
		if err != nil {
			return nil, err
		}
		return json.Marshal(bundle)
	})
	return cn
}

func (cc *chaosCluster) attachNetworkImpairment(idx int, baseDelay, jitter time.Duration, dropPct int, seed int64) {
	cn := cc.nodes[idx]
	if cn == nil {
		return
	}
	if cc.nodeCancels[idx] != nil {
		cc.nodeCancels[idx]()
	}
	nCtx, nCancel := context.WithCancel(context.Background())
	cc.nodeCancels[idx] = nCancel

	rng := rand.New(rand.NewSource(seed)) // #nosec G404 -- deterministic test fault-injection PRNG
	var mu sync.Mutex
	nextChaos := func() (time.Duration, bool) {
		mu.Lock()
		defer mu.Unlock()
		drop := dropPct > 0 && rng.Intn(100) < dropPct
		var extra time.Duration
		if jitter > 0 {
			extra = time.Duration(rng.Int63n(int64(jitter)))
		}
		return baseDelay + extra, drop
	}

	origVote := cn.engine.OnVoteBroadcast
	cn.engine.OnVoteBroadcast = func(v *consensus.Vote) {
		delay, drop := nextChaos()
		if drop || origVote == nil {
			return
		}
		cc.chaosWG.Add(1)
		go func() {
			defer cc.chaosWG.Done()
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-nCtx.Done():
				return
			case <-timer.C:
				origVote(v)
			}
		}()
	}

	origBlk := cn.engine.OnBlockBroadcast
	cn.engine.OnBlockBroadcast = func(blk *core.Block) {
		delay, drop := nextChaos()
		if drop || origBlk == nil {
			return
		}
		cc.chaosWG.Add(1)
		go func() {
			defer cc.chaosWG.Done()
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-nCtx.Done():
				return
			case <-timer.C:
				origBlk(blk)
			}
		}()
	}
}

func (cc *chaosCluster) crashNode(idx int) {
	cc.t.Helper()
	if cc.nodeCancels[idx] != nil {
		cc.nodeCancels[idx]()
		cc.nodeCancels[idx] = nil
	}
	if cc.nodes[idx] != nil {
		cc.nodes[idx].stop()
		cc.nodes[idx] = nil
	}
}

func (cc *chaosCluster) restartNode(idx int, blockInterval, roundTimeout time.Duration) {
	cc.t.Helper()
	cc.nodes[idx] = cc.bootNode(idx, blockInterval, roundTimeout)
}

func (cc *chaosCluster) connectMesh() {
	cc.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i := 0; i < len(cc.nodes); i++ {
		if cc.nodes[i] == nil {
			continue
		}
		for j := i + 1; j < len(cc.nodes); j++ {
			if cc.nodes[j] == nil {
				continue
			}
			if err := cc.nodes[j].p2pNode.Connect(ctx, cc.nodes[i].p2pNode.ListenAddrs()[0]); err != nil {
				cc.t.Fatalf("mesh connect %d -> %d: %v", j, i, err)
			}
		}
	}
}

func (cc *chaosCluster) partitionGroups(groupA, groupB []int) {
	for _, a := range groupA {
		for _, b := range groupB {
			if cc.nodes[a] != nil && cc.nodes[b] != nil {
				cc.nodes[a].p2pNode.BlockPeer(cc.nodes[b].p2pNode.Host().ID())
				cc.nodes[b].p2pNode.BlockPeer(cc.nodes[a].p2pNode.Host().ID())
			}
		}
	}
}

func (cc *chaosCluster) healAll() {
	cc.t.Helper()
	for i := 0; i < len(cc.nodes); i++ {
		for j := i + 1; j < len(cc.nodes); j++ {
			if cc.nodes[i] != nil && cc.nodes[j] != nil {
				cc.nodes[i].p2pNode.UnblockPeer(cc.nodes[j].p2pNode.Host().ID())
				cc.nodes[j].p2pNode.UnblockPeer(cc.nodes[i].p2pNode.Host().ID())
			}
		}
	}
	cc.connectMesh()

	var maxH uint64
	var owner *clusterNode
	for _, cn := range cc.nodes {
		if cn != nil && cn.engine.Height() > maxH {
			maxH = cn.engine.Height()
			owner = cn
		}
	}
	if owner != nil {
		for _, cn := range cc.nodes {
			if cn != nil && cn != owner && cn.engine.Height() < maxH {
				cn.syncer.ObservePeerHeight(owner.p2pNode.Host().ID().String(), maxH)
			}
		}
	}
}

func (cc *chaosCluster) startAll() {
	for _, cn := range cc.nodes {
		if cn != nil {
			cn.startConsensus()
		}
	}
}

func (cc *chaosCluster) stopAllConsensus() {
	for _, cn := range cc.nodes {
		if cn != nil {
			cn.stopConsensus()
		}
	}
}

func (cc *chaosCluster) alignAndVerify(extraAddrs [][crypto.AddressSize]byte) uint64 {
	cc.t.Helper()
	for i, cancel := range cc.nodeCancels {
		if cancel != nil {
			cancel()
			cc.nodeCancels[i] = nil
		}
	}
	cc.chaosWG.Wait()
	cc.stopAllConsensus()

	var maxH uint64
	var owner *clusterNode
	for _, cn := range cc.nodes {
		if cn != nil && cn.engine.Height() > maxH {
			maxH = cn.engine.Height()
			owner = cn
		}
	}
	for _, cn := range cc.nodes {
		if cn != nil && cn != owner && cn.engine.Height() < maxH {
			cn.syncer.ObservePeerHeight(owner.p2pNode.Host().ID().String(), maxH)
		}
	}
	waitUntil(cc.t, 15*time.Second, "all cluster nodes sync to identical tip height", func() bool {
		for _, cn := range cc.nodes {
			if cn != nil && cn.engine.Height() < maxH {
				return false
			}
		}
		return true
	})

	refTip := cc.nodes[0].engine.BlockByHeight(maxH - 1)
	if refTip == nil {
		cc.t.Fatalf("missing reference tip block at height %d", maxH-1)
	}
	for i, cn := range cc.nodes {
		if cn == nil {
			continue
		}
		blk := cn.engine.BlockByHeight(maxH - 1)
		if blk == nil || blk.Hash != refTip.Hash || blk.Header.StateRoot != refTip.Header.StateRoot {
			cc.t.Fatalf("node %d diverged at height %d", i, maxH-1)
		}
		if err := cn.blockStore.VerifyChainIntegrity(); err != nil {
			cc.t.Fatalf("node %d LevelDB integrity check failed: %v", i, err)
		}
	}

	var genesisSum uint64
	for _, bal := range cc.genesisCfg.Allocations {
		genesisSum += bal
	}
	var totalRewards, totalBurned uint64
	for h := uint64(1); h < maxH; h++ {
		blk := cc.nodes[0].engine.BlockByHeight(h)
		if blk == nil {
			cc.t.Fatalf("missing block %d during supply verification", h)
		}
		totalRewards += core.BlockReward(h)
		totalBurned += blk.Header.BurnedFees
	}
	expectedSupply := genesisSum + totalRewards - totalBurned

	seen := make(map[[crypto.AddressSize]byte]bool)
	var allAddrs [][crypto.AddressSize]byte
	for addr := range cc.genesisCfg.Allocations {
		if !seen[addr] {
			seen[addr] = true
			allAddrs = append(allAddrs, addr)
		}
	}
	for _, addr := range extraAddrs {
		if !seen[addr] {
			seen[addr] = true
			allAddrs = append(allAddrs, addr)
		}
	}
	var actualSum uint64
	for _, addr := range allAddrs {
		actualSum += cc.nodes[0].st.GetAccount(addr).Balance
	}
	if actualSum != expectedSupply {
		cc.t.Fatalf("supply conservation violated across cluster: actual=%d expected=%d (rewards=%d burned=%d)",
			actualSum, expectedSupply, totalRewards, totalBurned)
	}
	return maxH
}

func (cc *chaosCluster) stop() {
	for i, cancel := range cc.nodeCancels {
		if cancel != nil {
			cancel()
			cc.nodeCancels[i] = nil
		}
	}
	cc.chaosWG.Wait()
	for _, cn := range cc.nodes {
		if cn != nil {
			cn.stop()
		}
	}
}
