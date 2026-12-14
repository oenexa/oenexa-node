package p2p

import (
	"context"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase7_ParseDHTModeAndInvalidOption(t *testing.T) {
	cases := []struct {
		raw  string
		want DHTMode
	}{
		{"", DHTModeAuto},
		{"auto", DHTModeAuto},
		{"SERVER", DHTModeServer},
		{"client", DHTModeClient},
		{"auto_server", DHTModeAutoServer},
	}
	for _, tc := range cases {
		got, err := ParseDHTMode(tc.raw)
		if err != nil {
			t.Fatalf("ParseDHTMode(%q): %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("ParseDHTMode(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	if _, err := ParseDHTMode("bogus"); err == nil {
		t.Fatal("expected error for invalid dht_mode")
	}

	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}
	if _, err := NewNodeWithOptions(NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), NodeOptions{
		ListenPort: 0,
		EnableDHT:  true,
		DHTMode:    "invalid-mode",
	}); err == nil {
		t.Fatal("expected NewNodeWithOptions error on invalid DHTMode")
	}
}

func TestPhase7_KademliaDHTBootnodePeerDiscoveryAndFindPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	makeNode := func(mode string, boots []string) *Node {
		t.Helper()
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatalf("NewWallet: %v", err)
		}
		n, err := NewNodeWithOptions(NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), NodeOptions{
			ListenPort:           0,
			EnableDHT:            true,
			DHTMode:              mode,
			DHTProtocolPrefix:    "/oenexa",
			DHTRendezvous:        "oenexa-phase7-test",
			DHTBootstrapPeers:    boots,
			DHTDiscoveryInterval: 150 * time.Millisecond,
			MaxPeers:             16,
		})
		if err != nil {
			t.Fatalf("NewNodeWithOptions: %v", err)
		}
		if !n.DHTEnabled() {
			t.Fatal("expected DHTEnabled() == true")
		}
		return n
	}

	boot := makeNode("server", nil)
	defer func() { _ = boot.Close() }()
	if err := boot.Start(ctx); err != nil {
		t.Fatalf("boot.Start: %v", err)
	}
	bootAddr := boot.ListenAddrs()[0]

	peerA := makeNode("server", []string{bootAddr})
	defer func() { _ = peerA.Close() }()
	peerB := makeNode("client", []string{bootAddr})
	defer func() { _ = peerB.Close() }()

	if err := peerA.Connect(ctx, bootAddr); err != nil {
		t.Fatalf("peerA connect bootnode: %v", err)
	}
	if err := peerB.Connect(ctx, bootAddr); err != nil {
		t.Fatalf("peerB connect bootnode: %v", err)
	}

	if err := peerA.Start(ctx); err != nil {
		t.Fatalf("peerA.Start: %v", err)
	}
	if err := peerB.Start(ctx); err != nil {
		t.Fatalf("peerB.Start: %v", err)
	}

	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = peerA.DiscoverDHTPeers(ctx)
		_, _ = peerB.DiscoverDHTPeers(ctx)
		if peerA.Host().Network().Connectedness(peerB.Host().ID()) == network.Connected {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if peerA.Host().Network().Connectedness(peerB.Host().ID()) != network.Connected {
		t.Fatalf("expected peerA to discover and connect to peerB via Kademlia DHT (peerCount=%d, rtSize=%d)",
			peerA.PeerCount(), peerA.DHTRoutingTableSize())
	}
	if peerA.DHTRoutingTableSize() == 0 {
		t.Fatal("expected non-empty DHT routing table on peerA")
	}

	// Verify routed host peer resolution works via FindPeer through the bootnode.
	peerC := makeNode("client", []string{bootAddr})
	defer func() { _ = peerC.Close() }()
	if err := peerC.Connect(ctx, bootAddr); err != nil {
		t.Fatalf("peerC connect bootnode: %v", err)
	}
	if err := peerC.Start(ctx); err != nil {
		t.Fatalf("peerC.Start: %v", err)
	}
	foundInfo, err := peerC.FindPeer(ctx, peerA.Host().ID())
	if err != nil || foundInfo.ID != peerA.Host().ID() || len(foundInfo.Addrs) == 0 {
		t.Fatalf("expected FindPeer to resolve peerA via bootnode (bootRT=%d, peerCRT=%d), got info=%+v err=%v",
			boot.DHTRoutingTableSize(), peerC.DHTRoutingTableSize(), foundInfo, err)
	}

	_ = peerB.Close()
	if peerB.DHTEnabled() {
		t.Fatal("expected DHTEnabled() == false after Close")
	}
}

func TestPhase7_DHTChainIsolationAndBanFiltering(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	newServer := func(chainID uint64, boots []string) *Node {
		t.Helper()
		w, _ := crypto.NewWallet()
		n, err := NewNodeWithOptions(NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), NodeOptions{
			EnableDHT:            true,
			DHTMode:              "server",
			DHTBootstrapPeers:    boots,
			DHTDiscoveryInterval: 100 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewNodeWithOptions: %v", err)
		}
		n.SetChainID(chainID)
		return n
	}

	n1 := newServer(1, nil)
	defer func() { _ = n1.Close() }()
	n2 := newServer(2, nil)
	defer func() { _ = n2.Close() }()

	if n1.effectiveDHTRendezvous() == n2.effectiveDHTRendezvous() {
		t.Fatalf("expected chain-scoped DHT rendezvous tags to differ, both got %q", n1.effectiveDHTRendezvous())
	}

	boot := newServer(1, nil)
	defer func() { _ = boot.Close() }()
	_ = boot.Start(ctx)
	bootAddr := boot.ListenAddrs()[0]

	peerA := newServer(1, []string{bootAddr})
	defer func() { _ = peerA.Close() }()
	peerBad := newServer(1, []string{bootAddr})
	defer func() { _ = peerBad.Close() }()

	if err := peerA.Connect(ctx, bootAddr); err != nil {
		t.Fatalf("peerA connect boot: %v", err)
	}
	if err := peerBad.Connect(ctx, bootAddr); err != nil {
		t.Fatalf("peerBad connect boot: %v", err)
	}
	peerA.Reputation().Penalize(peerBad.Host().ID(), PenaltyInvalidBlock, "equivocation test")

	_ = peerBad.Start(ctx)
	_ = peerA.Start(ctx)
	time.Sleep(300 * time.Millisecond)
	_, _ = peerA.DiscoverDHTPeers(ctx)

	if peerA.Host().Network().Connectedness(peerBad.Host().ID()) == network.Connected {
		t.Fatal("DHT discovery must not dial banned peer")
	}

	if infos := parseBootstrapMultiaddrs([]string{"seed.oenexa.io:8765", "", bootAddr}); len(infos) != 1 {
		t.Fatalf("expected 1 valid multiaddr bootstrap peer, got %d", len(infos))
	}
}
