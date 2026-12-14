package test_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

func TestChaos_MultiRegionJitterChurnAndSnapshotSoak(t *testing.T) {
	chaosDuration := 2500 * time.Millisecond
	if !testing.Short() {
		chaosDuration = 4 * time.Second
	}
	if raw := os.Getenv("OENEXA_CHAOS_DURATION"); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			t.Fatalf("invalid OENEXA_CHAOS_DURATION %q: %v", raw, err)
		}
		chaosDuration = parsed
	}

	sender, _ := crypto.NewWallet()
	receiver, _ := crypto.NewWallet()
	obsWallet, _ := crypto.NewWallet()

	baseGoroutines := runtime.NumGoroutine()

	cc := newChaosCluster(
		t,
		map[[crypto.AddressSize]byte]uint64{sender.Address: 10_000 * core.OneONXC},
		100*time.Millisecond,
		320*time.Millisecond,
	)

	// Simulate asymmetric WAN latencies & 10% packet drops across two regions:
	// Region A (nodes 0,1): low jitter 15ms; Region B (nodes 2,3): higher latency 45ms + 10% drop.
	cc.attachNetworkImpairment(0, 10*time.Millisecond, 15*time.Millisecond, 5, 101)
	cc.attachNetworkImpairment(1, 10*time.Millisecond, 15*time.Millisecond, 5, 102)
	cc.attachNetworkImpairment(2, 35*time.Millisecond, 30*time.Millisecond, 10, 201)
	cc.attachNetworkImpairment(3, 35*time.Millisecond, 30*time.Millisecond, 10, 202)

	cc.connectMesh()
	time.Sleep(1500 * time.Millisecond)
	cc.startAll()

	// Stream signed transactions continuously while network chaos and rolling restarts occur.
	txDeadline := time.Now().Add(chaosDuration)
	nonce := uint64(0)
	for time.Now().Before(txDeadline) {
		tx := core.NewTransfer(sender.Address, receiver.Address, sender.PublicKey, nonce, core.OneONXC/10, core.InitialBaseFee*2)
		if err := tx.Sign(sender.PrivateKey); err != nil {
			t.Fatalf("sign tx nonce %d: %v", nonce, err)
		}
		targetIdx := int(nonce % 3) // Keep sending to online quorum nodes during node-3 crash test.
		if cc.nodes[targetIdx] != nil && cc.nodes[targetIdx].pool.Add(tx) == nil {
			_ = cc.nodes[targetIdx].p2pNode.BroadcastTx(context.Background(), tx)
			nonce++
		}

		if nonce == 4 {
			// Inject a rolling validator crash (node 3) while transactions continue streaming.
			cc.crashNode(3)
		}
		time.Sleep(180 * time.Millisecond)
	}

	// Ensure persistent validator HWM file exists on disk for restarted validator 3,
	// then bring validator 3 back online and verify convergence + snapshot fast-sync.
	hwmPath := filepath.Join(cc.nodeDirs[3], "validator_hwm.json")
	if _, err := os.Stat(hwmPath); err != nil {
		t.Fatalf("expected persisted validator_hwm.json at %s: %v", hwmPath, err)
	}

	cc.restartNode(3, 100*time.Millisecond, 320*time.Millisecond)
	cc.healAll()
	cc.nodes[3].startConsensus()

	// Ensure cluster commits past at least height >= 6 after healing.
	waitUntil(t, 20*time.Second, "healed multi-region cluster reaches height >= 6", func() bool {
		for _, cn := range cc.nodes {
			if cn.engine.Height() < 6 {
				return false
			}
		}
		return true
	})

	finalH := cc.alignAndVerify([][crypto.AddressSize]byte{sender.Address, receiver.Address})

	// Spin up a fresh 5th observer configured with FastSyncMinGap=2 and catch up via StateSnapshot!
	obs := startClusterNode(t, t.TempDir(), obsWallet, false, cc.genesis, cc.genesisCfg.Allocations, cc.vs)
	obs.syncer.SetFastSyncMinGap(2)

	connCtx, connCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer connCancel()
	if err := obs.p2pNode.Connect(connCtx, cc.nodes[0].p2pNode.ListenAddrs()[0]); err != nil {
		obs.stop()
		t.Fatalf("observer connect: %v", err)
	}
	obs.syncer.ObservePeerHeight(cc.nodes[0].p2pNode.Host().ID().String(), finalH)

	waitUntil(t, 15*time.Second, "observer snapshot fast-syncs to final chaos tip", func() bool {
		return obs.engine.Height() >= finalH
	})

	refTip := cc.nodes[0].engine.BlockByHeight(finalH - 1)
	obsTip := obs.engine.BlockByHeight(finalH - 1)
	if obsTip == nil || obsTip.Hash != refTip.Hash || obsTip.Header.StateRoot != refTip.Header.StateRoot {
		obs.stop()
		t.Fatalf("observer tip/StateRoot mismatch after snapshot sync across chaos campaign")
	}
	if err := obs.blockStore.VerifyChainIntegrity(); err != nil {
		obs.stop()
		t.Fatalf("observer LevelDB verification failed after snapshot fast-sync: %v", err)
	}

	obs.stop()
	cc.stop()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && runtime.NumGoroutine() > baseGoroutines+32 {
		runtime.Gosched()
		time.Sleep(100 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baseGoroutines+32 {
		t.Fatalf("goroutine leak suspected after chaos campaign: before=%d after=%d", baseGoroutines, after)
	}
}
