package p2p

import (
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase5_WANOptionsExternalAddrAndRelays(t *testing.T) {
	cases := []struct {
		raw      string
		fallback int
		want     string
	}{
		{raw: "/dns4/node1.oenexa.com/tcp/8765", fallback: 8765, want: "/dns4/node1.oenexa.com/tcp/8765"},
		{raw: "62.210.92.60:9001", fallback: 8765, want: "/ip4/62.210.92.60/tcp/9001"},
		{raw: "62.210.92.60", fallback: 8765, want: "/ip4/62.210.92.60/tcp/8765"},
		{raw: "[2001:db8::1]:8765", fallback: 8765, want: "/ip6/2001:db8::1/tcp/8765"},
		{raw: "seed.oenexa.com", fallback: 8765, want: "/dns4/seed.oenexa.com/tcp/8765"},
	}
	for _, tc := range cases {
		maAddr, err := parseExternalMultiaddr(tc.raw, tc.fallback)
		if err != nil {
			t.Fatalf("parseExternalMultiaddr(%q): %v", tc.raw, err)
		}
		if maAddr == nil || maAddr.String() != tc.want {
			t.Fatalf("parseExternalMultiaddr(%q) = %v, want %s", tc.raw, maAddr, tc.want)
		}
	}

	// Loopback nodes cleanly omit WAN NAT/ExternalAddr options.
	loopOpts, err := buildWANLibp2pOptions(NodeOptions{
		ListenPort:   0,
		ExternalAddr: "not-used-on-loopback",
		EnableNAT:    true,
		StaticRelays: []string{"invalid-multiaddr"},
	}, true)
	if err != nil || len(loopOpts) != 0 {
		t.Fatalf("expected zero WAN options on loopback, got len=%d err=%v", len(loopOpts), err)
	}

	// Invalid static relay fails cleanly on public nodes.
	if _, err := buildWANLibp2pOptions(NodeOptions{
		ListenPort:   8765,
		EnableNAT:    true,
		StaticRelays: []string{"/ip4/1.2.3.4/tcp/8765"}, // missing /p2p/<peerID>
	}, false); err == nil {
		t.Fatal("expected invalid relay without peer ID to fail")
	}

	w, _ := crypto.NewWallet()
	validRelay := "/ip4/62.210.92.60/tcp/8765/p2p/12D3KooWEUHkVvMQzTm7BavgubGszXiLvwQos3D1EBhisWYYjQZG"
	wanOpts, err := buildWANLibp2pOptions(NodeOptions{
		ListenPort:   0,
		ExternalAddr: "62.210.92.60:8765",
		EnableNAT:    true,
		StaticRelays: []string{validRelay},
	}, false)
	if err != nil || len(wanOpts) < 4 {
		t.Fatalf("expected valid WAN libp2p options, got len=%d err=%v", len(wanOpts), err)
	}

	// Ensure NewNodeWithOptions constructs cleanly in loopback test mode.
	n, err := NewNodeWithOptions(NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), NodeOptions{ListenPort: 0})
	if err != nil {
		t.Fatalf("NewNodeWithOptions: %v", err)
	}
	_ = n.Close()
}
