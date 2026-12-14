package test_test

import (
	"context"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

func TestChaos_Symmetric2v2SplitBrainSafetyAndAutoHeal(t *testing.T) {
	alice, _ := crypto.NewWallet()
	bob, _ := crypto.NewWallet()

	cc := newChaosCluster(
		t,
		map[[crypto.AddressSize]byte]uint64{alice.Address: 5_000 * core.OneONXC},
		100*time.Millisecond,
		300*time.Millisecond,
	)
	cc.connectMesh()
	time.Sleep(1500 * time.Millisecond)
	cc.startAll()

	// Commit initial transactions across the healthy 4-validator mesh.
	tx0 := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 0, 20*core.OneONXC, core.InitialBaseFee)
	if err := tx0.Sign(alice.PrivateKey); err != nil {
		t.Fatal(err)
	}
	_ = cc.nodes[0].pool.Add(tx0)
	_ = cc.nodes[0].p2pNode.BroadcastTx(context.Background(), tx0)

	waitUntil(t, 15*time.Second, "pre-partition consensus reaches height >= 3", func() bool {
		for _, cn := range cc.nodes {
			if cn.engine.Height() < 3 {
				return false
			}
		}
		return true
	})

	// Sever cross-region links into a 50%/50% split: Region A [0,1] vs Region B [2,3].
	cc.partitionGroups([]int{0, 1}, []int{2, 3})
	time.Sleep(250 * time.Millisecond)

	splitH0 := cc.nodes[0].engine.Height()
	splitH2 := cc.nodes[2].engine.Height()

	// Submit tx1 only on Region A while partitioned; neither half holds >2/3 quorum.
	tx1 := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 1, 15*core.OneONXC, core.InitialBaseFee)
	if err := tx1.Sign(alice.PrivateKey); err != nil {
		t.Fatal(err)
	}
	_ = cc.nodes[0].pool.Add(tx1)
	_ = cc.nodes[0].p2pNode.BroadcastTx(context.Background(), tx1)

	// Wait >3 BFT round timeouts (~1.2s) and prove zero conflicting commits occur.
	waitUntil(t, 8*time.Second, "partitioned halves advance BFT view-change rounds", func() bool {
		return cc.nodes[0].engine.Round() >= 2 && cc.nodes[2].engine.Round() >= 2
	})
	time.Sleep(400 * time.Millisecond)

	if h0 := cc.nodes[0].engine.Height(); h0 > splitH0+1 {
		t.Fatalf("Region A broke 2/3 BFT safety during 2v2 split: before=%d after=%d", splitH0, h0)
	}
	if h2 := cc.nodes[2].engine.Height(); h2 > splitH2+1 {
		t.Fatalf("Region B broke 2/3 BFT safety during 2v2 split: before=%d after=%d", splitH2, h2)
	}

	// Heal the partition cleanly without manual AdvanceRound or restarts.
	cc.healAll()

	targetH := splitH0
	if splitH2 > targetH {
		targetH = splitH2
	}
	targetH += 3
	waitUntil(t, 20*time.Second, "healed cluster automatically resumes consensus via round catch-up", func() bool {
		for _, cn := range cc.nodes {
			if cn.engine.Height() < targetH {
				return false
			}
		}
		return true
	})

	cc.alignAndVerify([][crypto.AddressSize]byte{alice.Address, bob.Address})
	if got := cc.nodes[0].st.GetAccount(bob.Address).Balance; got != 35*core.OneONXC {
		t.Fatalf("expected Bob balance 35 ONXC after pre/during-partition txs, got %d", got)
	}
}

func TestChaos_Asymmetric3v1PartitionAndHeal(t *testing.T) {
	alice, _ := crypto.NewWallet()
	bob, _ := crypto.NewWallet()

	cc := newChaosCluster(
		t,
		map[[crypto.AddressSize]byte]uint64{alice.Address: 5_000 * core.OneONXC},
		100*time.Millisecond,
		300*time.Millisecond,
	)
	cc.connectMesh()
	time.Sleep(1500 * time.Millisecond)
	cc.startAll()

	waitUntil(t, 15*time.Second, "initial healthy 4/4 quorum reaches height >= 2", func() bool {
		for _, cn := range cc.nodes {
			if cn.engine.Height() < 2 {
				return false
			}
		}
		return true
	})

	// Isolate validator 3 (25% minority) while [0,1,2] (75% majority) keep progressing.
	cc.partitionGroups([]int{0, 1, 2}, []int{3})
	time.Sleep(250 * time.Millisecond)

	isolatedStart := cc.nodes[3].engine.Height()
	tx := core.NewTransfer(alice.Address, bob.Address, alice.PublicKey, 0, 40*core.OneONXC, core.InitialBaseFee)
	if err := tx.Sign(alice.PrivateKey); err != nil {
		t.Fatal(err)
	}
	_ = cc.nodes[0].pool.Add(tx)
	_ = cc.nodes[0].p2pNode.BroadcastTx(context.Background(), tx)

	majorityTarget := isolatedStart + 4
	waitUntil(t, 20*time.Second, "3/4 majority partition commits across missing-proposer view-changes", func() bool {
		for i := 0; i < 3; i++ {
			if cc.nodes[i].engine.Height() < majorityTarget {
				return false
			}
		}
		return true
	})

	if h3 := cc.nodes[3].engine.Height(); h3 > isolatedStart+1 {
		t.Fatalf("isolated 25%% minority forged progress during 3v1 partition: before=%d after=%d", isolatedStart, h3)
	}

	// Reconnect node 3 and verify full block/state catch-up + resumed participation.
	cc.healAll()
	cc.alignAndVerify([][crypto.AddressSize]byte{alice.Address, bob.Address})

	if got := cc.nodes[3].st.GetAccount(bob.Address).Balance; got != 40*core.OneONXC {
		t.Fatalf("reconnected minority validator missed Bob balance update: got %d", got)
	}
}
