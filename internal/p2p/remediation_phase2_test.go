package p2p

import (
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/oenexa/oenexa/internal/core"
	oenexaCrypto "github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase2_NilIdentityIPv6SubnetAndPexFilter(t *testing.T) {
	if _, err := NewNode(nil, 0); err == nil {
		t.Fatal("expected explicit error for nil Identity in NewNode")
	}

	ip6a := net.ParseIP("2001:db8:1234:1::10")
	ip6b := net.ParseIP("2001:db8:1234:abcd::99")
	ip6other := net.ParseIP("2001:db8:5678::1")
	if subnetKey(ip6a) != subnetKey(ip6b) {
		t.Fatalf("expected same /48 subnet key for %s and %s", ip6a, ip6b)
	}
	if subnetKey(ip6a) == subnetKey(ip6other) {
		t.Fatalf("expected different /48 subnet keys for %s and %s", ip6a, ip6other)
	}

	if pexAllowedIP(net.ParseIP("127.0.0.1"), false) {
		t.Fatal("public PEX must reject loopback IP")
	}
	if pexAllowedIP(net.ParseIP("10.1.2.3"), false) || pexAllowedIP(net.ParseIP("169.254.169.254"), false) {
		t.Fatal("public PEX must reject RFC1918 and link-local metadata IPs")
	}
	if !pexAllowedIP(net.ParseIP("127.0.0.1"), true) {
		t.Fatal("loopbackOnly PEX should permit 127.0.0.1 for local clusters")
	}
	if !pexAllowedIP(net.ParseIP("8.8.8.8"), false) || !pexAllowedIP(net.ParseIP("2001:4860:4860::8888"), false) {
		t.Fatal("public PEX should permit global routable IPv4/IPv6 addresses")
	}
}

func TestPhase2_ReputationPrunePreservesActiveBans(t *testing.T) {
	rm := NewReputationManager(nil)
	attacker := peer.ID("long-banned-attacker")
	rm.Penalize(attacker, BaseReputation+PenaltyInvalidBlock, "long ban")
	if !rm.IsBanned(attacker) {
		t.Fatal("expected attacker banned")
	}

	// Fill remaining tracked peer slots with unbanned peers.
	for i := 0; i < maxTrackedPeers+25; i++ {
		rm.Reward(peer.ID(fmt.Sprintf("peer-%d", i)), 1)
	}
	if rm.Count() > maxTrackedPeers {
		t.Fatalf("ReputationManager exceeded maxTrackedPeers: %d", rm.Count())
	}
	if !rm.IsBanned(attacker) {
		t.Fatal("pruneLocked evicted active 24h ban prematurely")
	}
}

func TestPhase2_RelayPenaltyDoesNotOneShotBan(t *testing.T) {
	w, _ := oenexaCrypto.NewWallet()
	n, err := NewNode(NewIdentity(w.PublicKey, w.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		t.Fatalf("NewNode: %v", err)
	}
	defer func() { _ = n.Close() }()

	relay := peer.ID("relay-neighbor")
	n.OnBlockReceived = func(_ peer.ID, _ *core.Block) error {
		return errors.New("upstream consensus rejection")
	}

	blk, _ := core.NewBlock(1, oenexaCrypto.ZeroHash, oenexaCrypto.Hash256([]byte("r")), time.Now().UnixNano(), w.Address, nil, 0, core.InitialBaseFee, 0)
	_ = n.ProcessIncomingBlock(relay, blk)
	if n.rm.IsBanned(relay) {
		t.Fatal("single upstream invalid block relay must not 1-shot ban neighbor")
	}
	_ = n.ProcessIncomingBlock(relay, blk)
	if !n.rm.IsBanned(relay) {
		t.Fatal("repeated invalid block relays must reach BanThreshold")
	}
}
