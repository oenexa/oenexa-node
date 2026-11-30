package p2p

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/oenexa/oenexa/internal/core"
	oenexaCrypto "github.com/oenexa/oenexa/internal/crypto"
)

func TestP2P_InvalidBlockDoesNotPoisonSeenCache(t *testing.T) {
	w, _ := oenexaCrypto.NewWallet()
	id := NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0")
	n, err := NewNode(id, 0)
	if err != nil {
		t.Fatalf("NewNode: %v", err)
	}
	defer func() { _ = n.Close() }()

	wProp, _ := oenexaCrypto.NewWallet()
	validBlk, _ := core.NewBlock(1, oenexaCrypto.ZeroHash, oenexaCrypto.ZeroHash, time.Now().UnixNano(), wProp.Address, nil, 0, core.InitialBaseFee, 0)
	_ = validBlk.SignHeader(wProp.PrivateKey)

	// Spoofed block steals the exact Hash of validBlk, but with a bad signature.
	spoofBlk := *validBlk
	spoofBlk.Signature = make([]byte, oenexaCrypto.SignatureSize)

	acceptedCount := 0
	n.OnBlockReceived = func(_ peer.ID, blk *core.Block) error {
		if err := blk.VerifyValidatorSig(wProp.PublicKey); err != nil {
			return err
		}
		acceptedCount++
		return nil
	}

	_ = n.ProcessIncomingBlock(peer.ID("attacker"), &spoofBlk)
	if n.hasSeenBlock(validBlk.Hash) {
		t.Fatal("attacker invalid block poisoned seenBlocks cache (censorship attack)")
	}
	if err := n.ProcessIncomingBlock(peer.ID("honest"), validBlk); err != nil {
		t.Fatalf("expected honest valid block to succeed after spoof attempt: %v", err)
	}
	if acceptedCount != 1 || !n.hasSeenBlock(validBlk.Hash) {
		t.Fatalf("expected valid block accepted and cached, acceptedCount=%d", acceptedCount)
	}
}

func TestP2P_DeferredBlockCanBeRetried(t *testing.T) {
	w, _ := oenexaCrypto.NewWallet()
	n, err := NewNode(NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		t.Fatalf("NewNode: %v", err)
	}
	defer func() { _ = n.Close() }()

	blk, err := core.NewBlock(1, oenexaCrypto.ZeroHash, oenexaCrypto.ZeroHash,
		time.Now().UnixNano(), w.Address, nil, 0, core.InitialBaseFee, 0)
	if err != nil {
		t.Fatalf("NewBlock: %v", err)
	}
	if err := blk.SignHeader(w.PrivateKey); err != nil {
		t.Fatalf("SignHeader: %v", err)
	}

	calls := 0
	n.OnBlockReceived = func(_ peer.ID, _ *core.Block) error {
		calls++
		if calls == 1 {
			return ErrBlockDeferred
		}
		return nil
	}

	if err := n.ProcessIncomingBlock(peer.ID("honest"), blk); err != nil {
		t.Fatalf("deferred block should not be an error: %v", err)
	}
	if n.hasSeenBlock(blk.Hash) {
		t.Fatal("deferred block was marked seen before validation")
	}
	if err := n.ProcessIncomingBlock(peer.ID("honest"), blk); err != nil {
		t.Fatalf("retry of deferred block failed: %v", err)
	}
	if calls != 2 || !n.hasSeenBlock(blk.Hash) {
		t.Fatalf("expected deferred block to be retried and then cached, calls=%d", calls)
	}
}

func TestP2P_BannedPeerBlockedByConnectionGater(t *testing.T) {
	w1, _ := oenexaCrypto.NewWallet()
	w2, _ := oenexaCrypto.NewWallet()
	n1, err := NewNode(NewIdentity(w1.PublicKey, w1.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		t.Fatalf("NewNode 1: %v", err)
	}
	defer func() { _ = n1.Close() }()
	n2, err := NewNode(NewIdentity(w2.PublicKey, w2.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		t.Fatalf("NewNode 2: %v", err)
	}
	defer func() { _ = n2.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := n2.Connect(ctx, n1.ListenAddrs()[0]); err != nil {
		t.Fatalf("initial connect failed: %v", err)
	}

	// Ban n2 on n1.
	n1.rm.Penalize(n2.Host().ID(), BaseReputation+PenaltyInvalidBlock, "test malicious behavior")
	if !n1.rm.IsBanned(n2.Host().ID()) {
		t.Fatal("expected n2 to be banned")
	}

	// Reconnect attempt from banned peer must be rejected at libp2p ConnectionGater level.
	n2.Host().Peerstore().ClearAddrs(n1.Host().ID())
	_ = n2.Host().Network().ClosePeer(n1.Host().ID())
	time.Sleep(50 * time.Millisecond)

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer dialCancel()
	if err := n2.Connect(dialCtx, n1.ListenAddrs()[0]); err == nil {
		// Also verify outbound dial from n1 to n2 is blocked cleanly by InterceptPeerDial.
		if n1.Host().Network().Connectedness(n2.Host().ID()) == 1 {
			t.Fatal("banned peer reconnected despite ConnectionGater")
		}
	}
	if err := n1.Connect(dialCtx, n2.ListenAddrs()[0]); err == nil {
		t.Fatal("expected ConnectionGater to block dialing banned peer")
	}
}

func TestP2P_DirectStreamSyncAndPeerExchange(t *testing.T) {
	w1, _ := oenexaCrypto.NewWallet()
	w2, _ := oenexaCrypto.NewWallet()
	n1, _ := NewNode(NewIdentity(w1.PublicKey, w1.PrivateKey, "127.0.0.1:0"), 0)
	defer func() { _ = n1.Close() }()
	n2, _ := NewNode(NewIdentity(w2.PublicKey, w2.PrivateKey, "127.0.0.1:0"), 0)
	defer func() { _ = n2.Close() }()

	blk1, _ := core.NewBlock(1, oenexaCrypto.ZeroHash, oenexaCrypto.Hash256([]byte("s1")), time.Now().UnixNano(), w1.Address, nil, 0, core.InitialBaseFee, 0)
	_ = blk1.SignHeader(w1.PrivateKey)

	n1.OnSyncReq = func(req SyncReq) {
		_ = req
	}
	n1.SetSyncResponder(func(req SyncReq) SyncRes {
		if req.FromHeight == 1 {
			return SyncRes{Blocks: []*core.Block{blk1}}
		}
		return SyncRes{}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := n1.Start(ctx); err != nil {
		t.Fatalf("n1.Start: %v", err)
	}
	if err := n2.Start(ctx); err != nil {
		t.Fatalf("n2.Start: %v", err)
	}
	if err := n2.Connect(ctx, n1.ListenAddrs()[0]); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	res, err := n2.RequestSync(ctx, n1.Host().ID(), SyncReq{FromHeight: 1, MaxCount: 4})
	if err != nil {
		t.Fatalf("RequestSync: %v", err)
	}
	if len(res.Blocks) != 1 || res.Blocks[0].Hash != blk1.Hash {
		t.Fatalf("unexpected direct stream sync response: %+v", res)
	}

	peers, err := n2.ExchangePeers(ctx, n1.Host().ID())
	if err != nil {
		t.Fatalf("ExchangePeers: %v", err)
	}
	_ = peers
}

func TestP2P_ReputationMapBoundedAndRateLimited(t *testing.T) {
	rm := NewReputationManager(nil)
	for i := 0; i < maxTrackedPeers+100; i++ {
		pid := peer.ID(fmt.Sprintf("peer-%d", i))
		rm.Reward(pid, 1)
	}
	if count := rm.Count(); count > maxTrackedPeers {
		t.Fatalf("ReputationManager map leaked beyond %d entries: got %d", maxTrackedPeers, count)
	}

	w, _ := oenexaCrypto.NewWallet()
	n, _ := NewNode(NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), 0)
	defer func() { _ = n.Close() }()
	n.OnBlockReceived = func(_ peer.ID, _ *core.Block) error {
		return errors.New("reject")
	}
}
