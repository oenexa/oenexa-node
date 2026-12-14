package p2p

import (
	"context"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestNode_BlockPeerAndUnblockPeerPartitionFirewall(t *testing.T) {
	w1, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	w2, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}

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

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := n1.Start(ctx); err != nil {
		t.Fatalf("n1.Start: %v", err)
	}
	if err := n2.Start(ctx); err != nil {
		t.Fatalf("n2.Start: %v", err)
	}

	connCtx, connCancel := context.WithTimeout(ctx, 5*time.Second)
	defer connCancel()
	if err := n1.Connect(connCtx, n2.ListenAddrs()[0]); err != nil {
		t.Fatalf("initial connect: %v", err)
	}
	if n1.PeerCount() == 0 {
		t.Fatal("expected connected peer before firewall block")
	}

	n1.BlockPeer(n2.Host().ID())
	n2.BlockPeer(n1.Host().ID())
	if !n1.IsPeerBlocked(n2.Host().ID()) || !n2.IsPeerBlocked(n1.Host().ID()) {
		t.Fatal("expected IsPeerBlocked to report true on both sides")
	}

	if err := n1.Connect(connCtx, n2.ListenAddrs()[0]); err == nil {
		t.Fatal("expected blocked dial to fail at ConnectionGater")
	}
	if n1.PeerCount() != 0 {
		t.Fatalf("expected 0 peers during firewall block, got %d", n1.PeerCount())
	}

	n1.UnblockPeer(n2.Host().ID())
	n2.UnblockPeer(n1.Host().ID())
	if err := n1.Connect(connCtx, n2.ListenAddrs()[0]); err != nil {
		t.Fatalf("expected reconnect after UnblockPeer to succeed: %v", err)
	}
	if n1.PeerCount() == 0 {
		t.Fatal("expected peer connection restored after partition heal")
	}
}
