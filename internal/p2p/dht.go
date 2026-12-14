package p2p

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/routing"
	ma "github.com/multiformats/go-multiaddr"
)

const (
	defaultDHTProtocolPrefix    = "/oenexa"
	defaultDHTDiscoveryInterval = 30 * time.Second
	defaultDHTMaxPeers          = 25
	maxDHTStreamBytes           = 256 * 1024
)

// DHTMode configures how a node participates in the ONX Network Kademlia overlay.
type DHTMode int

const (
	DHTModeAuto DHTMode = iota
	DHTModeClient
	DHTModeServer
	DHTModeAutoServer
)

type dhtService struct {
	mu           sync.Mutex
	active       bool
	closed       bool
	mode         DHTMode
	prefix       string
	protoID      protocol.ID
	rendezvous   string
	bootInfos    []peer.AddrInfo
	interval     time.Duration
	maxPeers     int
	loopbackOnly bool

	host  host.Host
	table *kademliaTable
	node  *Node

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// ParseDHTMode parses a configured DHT routing mode string.
func ParseDHTMode(raw string) (DHTMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return DHTModeAuto, nil
	case "server":
		return DHTModeServer, nil
	case "client":
		return DHTModeClient, nil
	case "auto_server", "autoserver":
		return DHTModeAutoServer, nil
	default:
		return DHTModeAuto, fmt.Errorf("invalid p2p.dht_mode %q (expected auto|server|client|auto_server)", raw)
	}
}

func parseBootstrapMultiaddrs(addrs []string) []peer.AddrInfo {
	var maddrs []ma.Multiaddr
	for _, raw := range addrs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !strings.HasPrefix(trimmed, "/") {
			continue
		}
		if m, err := ma.NewMultiaddr(trimmed); err == nil {
			maddrs = append(maddrs, m)
		}
	}
	if len(maddrs) == 0 {
		return nil
	}
	infos, err := peer.AddrInfosFromP2pAddrs(maddrs...)
	if err != nil {
		return nil
	}
	return infos
}

func (n *Node) buildHostOptions(opts NodeOptions, loopbackOnly bool) ([]libp2p.Option, error) {
	libOpts, err := buildWANLibp2pOptions(opts, loopbackOnly)
	if err != nil {
		return nil, err
	}
	if !opts.EnableDHT {
		return libOpts, nil
	}
	dhtOpt, err := n.prepareDHTOption(opts, loopbackOnly)
	if err != nil {
		return nil, err
	}
	return append(libOpts, dhtOpt), nil
}

func (n *Node) prepareDHTOption(opts NodeOptions, loopbackOnly bool) (libp2p.Option, error) {
	mode, err := ParseDHTMode(opts.DHTMode)
	if err != nil {
		return nil, err
	}
	prefix := strings.TrimSpace(opts.DHTProtocolPrefix)
	if prefix == "" {
		prefix = defaultDHTProtocolPrefix
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	prefix = strings.TrimRight(prefix, "/")
	interval := opts.DHTDiscoveryInterval
	if interval <= 0 {
		interval = defaultDHTDiscoveryInterval
	}
	maxPeers := opts.MaxPeers
	if maxPeers <= 0 {
		maxPeers = defaultDHTMaxPeers
	}

	svc := &dhtService{
		active:       true,
		mode:         mode,
		prefix:       prefix,
		protoID:      protocol.ID(prefix + "/dht/1.0.0"),
		rendezvous:   strings.TrimSpace(opts.DHTRendezvous),
		bootInfos:    parseBootstrapMultiaddrs(opts.DHTBootstrapPeers),
		interval:     interval,
		maxPeers:     maxPeers,
		loopbackOnly: loopbackOnly,
		node:         n,
	}
	n.dhtSvc = svc

	return libp2p.Routing(func(h host.Host) (routing.PeerRouting, error) {
		svc.mu.Lock()
		svc.host = h
		svc.table = newKademliaTable(h.ID(), svc.prefix, svc.loopbackOnly)
		now := time.Now()
		for _, bi := range svc.bootInfos {
			svc.table.Upsert(bi, now)
		}
		svc.mu.Unlock()
		return svc, nil
	}), nil
}

func (svc *dhtService) seedFromHost() {
	svc.mu.Lock()
	h := svc.host
	tbl := svc.table
	svc.mu.Unlock()
	if h == nil || tbl == nil {
		return
	}
	now := time.Now()
	for _, pid := range h.Network().Peers() {
		if svc.node != nil && svc.node.rm != nil && svc.node.rm.IsBanned(pid) {
			tbl.Remove(pid)
			continue
		}
		tbl.Upsert(peer.AddrInfo{ID: pid, Addrs: h.Peerstore().Addrs(pid)}, now)
	}
}

func (n *Node) effectiveDHTRendezvous() string {
	if n.dhtSvc != nil && n.dhtSvc.rendezvous != "" {
		return n.dhtSvc.rendezvous
	}
	return fmt.Sprintf("oenexa-chain-%d", n.effectiveChainID())
}

func (n *Node) startDHT(ctx context.Context) {
	if n == nil || n.dhtSvc == nil || n.host == nil {
		return
	}
	svc := n.dhtSvc
	svc.mu.Lock()
	if svc.closed || !svc.active {
		svc.mu.Unlock()
		return
	}
	n.host.SetStreamHandler(svc.protoID, n.handleDHTStream)
	dhtCtx, cancel := context.WithCancel(ctx)
	svc.cancel = cancel
	svc.wg.Add(1)
	svc.mu.Unlock()

	log.Printf("[p2p] Kademlia DHT enabled (proto=%s, rendezvous=%s)", svc.protoID, n.effectiveDHTRendezvous())
	go n.dhtDiscoveryLoop(dhtCtx, svc)
}

func (n *Node) dhtDiscoveryLoop(ctx context.Context, svc *dhtService) {
	defer svc.wg.Done()
	ticker := time.NewTicker(svc.interval)
	defer ticker.Stop()

	initTimer := time.NewTimer(250 * time.Millisecond)
	defer initTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
			_, _ = n.DiscoverDHTPeers(ctx)
		case <-ticker.C:
			_, _ = n.DiscoverDHTPeers(ctx)
		}
	}
}

// TriggerDHTDiscovery runs a single asynchronous DHT announce + peer-discovery pass.
func (n *Node) TriggerDHTDiscovery(ctx context.Context) {
	if n == nil || n.dhtSvc == nil {
		return
	}
	svc := n.dhtSvc
	svc.mu.Lock()
	if svc.closed || !svc.active {
		svc.mu.Unlock()
		return
	}
	svc.wg.Add(1)
	svc.mu.Unlock()

	go func() {
		defer svc.wg.Done()
		dCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, _ = n.DiscoverDHTPeers(dCtx)
	}()
}

// DiscoverDHTPeers announces this node under the network rendezvous tag and dials newly discovered peers.
func (n *Node) DiscoverDHTPeers(ctx context.Context) (int, error) {
	if n == nil || n.host == nil || n.dhtSvc == nil {
		return 0, errors.New("p2p DHT is not enabled")
	}
	svc := n.dhtSvc
	svc.mu.Lock()
	closed := svc.closed
	tbl := svc.table
	svc.mu.Unlock()
	if closed || tbl == nil {
		return 0, errors.New("p2p DHT not initialized")
	}

	svc.seedFromHost()
	ns := n.effectiveDHTRendezvous()
	selfAddrs := n.ListenAddrs()
	if len(selfAddrs) > 4 {
		selfAddrs = selfAddrs[:4]
	}

	var discoveredRaw []string
	for _, sp := range tbl.ClosestPeers(n.host.ID(), dhtAlpha*2) {
		if n.rm != nil && n.rm.IsBanned(sp.ID) {
			tbl.Remove(sp.ID)
			continue
		}
		if resp, err := svc.sendDHTRequest(ctx, sp.ID, dhtRPCMsg{
			Op: "announce", Rendezvous: ns, SelfAddrs: selfAddrs,
		}); err == nil {
			discoveredRaw = append(discoveredRaw, resp.Peers...)
			discoveredRaw = append(discoveredRaw, resp.Closest...)
		}
	}

	now := time.Now()
	connected := 0
	for _, raw := range discoveredRaw {
		info, err := peer.AddrInfoFromString(raw)
		if err != nil || info.ID == "" || info.ID == n.host.ID() {
			continue
		}
		if n.rm != nil && n.rm.IsBanned(info.ID) {
			tbl.Remove(info.ID)
			continue
		}
		filtered := filterPeerAddrInfo(*info, svc.loopbackOnly)
		if len(filtered.Addrs) == 0 {
			continue
		}
		tbl.Upsert(filtered, now)
		if n.host.Network().Connectedness(filtered.ID) == network.Connected {
			continue
		}
		if n.PeerCount() >= svc.maxPeers {
			break
		}
		cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if cErr := n.host.Connect(cCtx, filtered); cErr == nil {
			connected++
		}
		cancel()
	}
	return connected, nil
}

// DHTEnabled reports whether Kademlia DHT peer routing is active on this node.
func (n *Node) DHTEnabled() bool {
	if n == nil || n.dhtSvc == nil {
		return false
	}
	n.dhtSvc.mu.Lock()
	defer n.dhtSvc.mu.Unlock()
	return n.dhtSvc.active && !n.dhtSvc.closed
}

// DHTRoutingTableSize returns the number of peers tracked in Kademlia XOR buckets.
func (n *Node) DHTRoutingTableSize() int {
	if n == nil || n.dhtSvc == nil {
		return 0
	}
	n.dhtSvc.mu.Lock()
	tbl := n.dhtSvc.table
	n.dhtSvc.mu.Unlock()
	if tbl == nil {
		return 0
	}
	return tbl.Size()
}

// FindPeer resolves a peer ID's multiaddresses via the Kademlia XOR routing overlay.
func (n *Node) FindPeer(ctx context.Context, pid peer.ID) (peer.AddrInfo, error) {
	if n == nil || n.dhtSvc == nil {
		return peer.AddrInfo{}, errors.New("p2p DHT is not enabled")
	}
	return n.dhtSvc.FindPeer(ctx, pid)
}

func (n *Node) closeDHT() {
	if n == nil || n.dhtSvc == nil {
		return
	}
	svc := n.dhtSvc
	svc.mu.Lock()
	svc.closed = true
	svc.active = false
	cancel := svc.cancel
	svc.cancel = nil
	protoID := svc.protoID
	h := svc.host
	svc.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	svc.wg.Wait()
	if h != nil {
		h.RemoveStreamHandler(protoID)
	}
}
