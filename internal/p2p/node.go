package p2p

import (
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/control"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/discovery/mdns"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"

	"github.com/oenexa/oenexa/internal/core"
	oenexaCrypto "github.com/oenexa/oenexa/internal/crypto"
)

const (
	TxTopic             = "/oenexa/tx/1.0.0"
	BlockTopic          = "/oenexa/block/1.0.0"
	VoteTopic           = "/oenexa/vote/1.0.0"
	SyncReqTopic        = "/oenexa/syncreq/1.0.0"
	SyncResTopic        = "/oenexa/syncres/1.0.0"
	SyncStreamProtocol  = "/oenexa/sync/1.0.0"
	PexStreamProtocol   = "/oenexa/pex/1.0.0"
	DiscoveryServiceTag = "oenexa-network-discovery"

	maxSyncStreamReqBytes  = 16 * 1024
	maxSyncStreamRespBytes = 16 * 1024 * 1024
	maxPexStreamBytes      = 256 * 1024
	maxPeersPerPublic24    = 4
	streamIOTimeout        = 10 * time.Second
)

// SyncReq describes a height-bounded block range request.
type SyncReq struct {
	FromHeight uint64 `json:"from_height"`
	MaxCount   uint32 `json:"max_count"`
}

// SyncRes returns a contiguous slice of requested blocks.
type SyncRes struct {
	Blocks []*core.Block `json:"blocks"`
}

// banGater implements connmgr.ConnectionGater to reject banned peers and enforce
// public IPv4 /24 subnet diversity at the libp2p transport/handshake layer.
type banGater struct {
	node *Node
}

func (g *banGater) allowAddr(m ma.Multiaddr) bool {
	if g.node == nil || g.node.host == nil || m == nil {
		return true
	}
	ip, err := manet.ToIP(m)
	if err != nil || ip == nil || ip.IsLoopback() || ip.IsPrivate() {
		return true
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return true
	}
	subnet := fmt.Sprintf("%d.%d.%d", ip4[0], ip4[1], ip4[2])
	sameSubnet := 0
	for _, pid := range g.node.host.Network().Peers() {
		for _, con := range g.node.host.Network().ConnsToPeer(pid) {
			peerIP, err := manet.ToIP(con.RemoteMultiaddr())
			if err != nil || peerIP == nil {
				continue
			}
			if p4 := peerIP.To4(); p4 != nil {
				if fmt.Sprintf("%d.%d.%d", p4[0], p4[1], p4[2]) == subnet {
					sameSubnet++
					break
				}
			}
		}
	}
	return sameSubnet < maxPeersPerPublic24
}

func (g *banGater) InterceptPeerDial(p peer.ID) bool {
	if g.node != nil && g.node.rm != nil && g.node.rm.IsBanned(p) {
		return false
	}
	return true
}

func (g *banGater) InterceptAddrDial(p peer.ID, m ma.Multiaddr) bool {
	if !g.InterceptPeerDial(p) {
		return false
	}
	return g.allowAddr(m)
}

func (g *banGater) InterceptAccept(addrs network.ConnMultiaddrs) bool {
	if addrs == nil {
		return true
	}
	return g.allowAddr(addrs.RemoteMultiaddr())
}

func (g *banGater) InterceptSecured(_ network.Direction, p peer.ID, _ network.ConnMultiaddrs) bool {
	return g.InterceptPeerDial(p)
}

func (g *banGater) InterceptUpgraded(c network.Conn) (bool, control.DisconnectReason) {
	if c != nil && !g.InterceptPeerDial(c.RemotePeer()) {
		return false, 0
	}
	return true, 0
}

// Node is the libp2p network participant.
type Node struct {
	host     host.Host
	pubsub   *pubsub.PubSub
	identity *Identity

	txTopic      *pubsub.Topic
	blockTopic   *pubsub.Topic
	voteTopic    *pubsub.Topic
	syncReqTopic *pubsub.Topic
	syncResTopic *pubsub.Topic

	txSub      *pubsub.Subscription
	blockSub   *pubsub.Subscription
	voteSub    *pubsub.Subscription
	syncReqSub *pubsub.Subscription
	syncResSub *pubsub.Subscription

	// Deduplication & rate-limiting caches
	seenMu     sync.RWMutex
	seenTxs    map[[oenexaCrypto.HashSize]byte]time.Time
	seenBlocks map[[oenexaCrypto.HashSize]byte]time.Time

	// Worker pool for parallel transaction processing
	txChan chan struct {
		pid peer.ID
		tx  *core.Transaction
	}

	// Hooks
	OnTxReceived    func(peer.ID, *core.Transaction) error
	OnBlockReceived func(peer.ID, *core.Block) error
	OnVoteReceived  func([]byte)
	OnVoteValidated func(peer.ID, []byte) error
	OnSyncReq       func(SyncReq)
	OnSyncRes       func(SyncRes)

	syncMu          sync.RWMutex
	syncResponder   func(SyncReq) SyncRes
	expectedChainID uint64
	loopbackOnly    bool
	mdnsDisabled    bool
	mdnsService     io.Closer

	rm *ReputationManager
}

// mdnsNotifee handles mDNS peer discovery events.
type mdnsNotifee struct {
	h  host.Host
	rm *ReputationManager
}

func (n *mdnsNotifee) HandlePeerFound(pi peer.AddrInfo) {
	if pi.ID == n.h.ID() {
		return
	}
	if n.rm != nil && n.rm.IsBanned(pi.ID) {
		return
	}
	log.Printf("[p2p] Discovered peer via mDNS: %s", pi.ID.String())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := n.h.Connect(ctx, pi); err != nil {
		log.Printf("[p2p] Failed to connect to discovered peer: %v", err)
	}
}

// NewNode creates a libp2p node with active ConnectionGater anti-Sybil/eclipse defense.
func NewNode(local *Identity, listenPort int) (*Node, error) {
	seed := oenexaCrypto.Hash256(local.PrivateKey)
	edKey := ed25519.NewKeyFromSeed(seed[:32])

	privKey, err := crypto.UnmarshalEd25519PrivateKey(edKey)
	if err != nil {
		return nil, fmt.Errorf("failed to generate libp2p key: %w", err)
	}

	listenHost := "0.0.0.0"
	loopbackOnly := false
	if local != nil {
		trimmed := strings.TrimSpace(local.ListenAddr)
		if strings.HasPrefix(trimmed, "127.0.0.1:") || trimmed == "127.0.0.1" ||
			strings.HasPrefix(trimmed, "localhost:") || trimmed == "localhost" {
			listenHost = "127.0.0.1"
			loopbackOnly = true
		}
	}
	listenAddr := fmt.Sprintf("/ip4/%s/tcp/%d", listenHost, listenPort)

	cm, err := connmgr.NewConnManager(50, 200, connmgr.WithGracePeriod(time.Minute))
	if err != nil {
		return nil, fmt.Errorf("connmgr: %w", err)
	}

	n := &Node{
		identity:     local,
		loopbackOnly: loopbackOnly,
		seenTxs:      make(map[[oenexaCrypto.HashSize]byte]time.Time),
		seenBlocks:   make(map[[oenexaCrypto.HashSize]byte]time.Time),
		txChan: make(chan struct {
			pid peer.ID
			tx  *core.Transaction
		}, 2048),
	}
	n.rm = NewReputationManager(n)
	gater := &banGater{node: n}

	h, err := libp2p.New(
		libp2p.ListenAddrStrings(listenAddr),
		libp2p.Identity(privKey),
		libp2p.DefaultTransports,
		libp2p.DefaultSecurity,
		libp2p.DefaultMuxers,
		libp2p.ConnectionManager(cm),
		libp2p.ConnectionGater(gater),
	)
	if err != nil {
		return nil, fmt.Errorf("libp2p.New: %w", err)
	}
	n.host = h

	ps, err := pubsub.NewGossipSub(context.Background(), h)
	if err != nil {
		_ = h.Close()
		return nil, fmt.Errorf("pubsub.NewGossipSub: %w", err)
	}
	n.pubsub = ps
	return n, nil
}

// Host exposes the underlying libp2p host.
func (n *Node) Host() host.Host { return n.host }

// Reputation exposes the node's peer reputation manager.
func (n *Node) Reputation() *ReputationManager { return n.rm }

// SetSyncResponder sets the callback used to serve direct /oenexa/sync/1.0.0 stream requests.
func (n *Node) SetSyncResponder(fn func(SyncReq) SyncRes) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	n.syncResponder = fn
}

// SetChainID configures the expected transaction ChainID validated on incoming gossip.
func (n *Node) SetChainID(chainID uint64) {
	if n == nil || chainID == 0 {
		return
	}
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	n.expectedChainID = chainID
}

func (n *Node) effectiveChainID() uint64 {
	n.syncMu.RLock()
	id := n.expectedChainID
	n.syncMu.RUnlock()
	if id == 0 {
		return core.ChainID
	}
	return id
}

// SetMDNSDisabled toggles multicast LAN peer discovery (useful when binding local test clusters).
func (n *Node) SetMDNSDisabled(disabled bool) {
	if n == nil {
		return
	}
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	n.mdnsDisabled = disabled
}

// Start begins stream handlers, peer discovery, and GossipSub loops.
func (n *Node) Start(ctx context.Context) error {
	log.Printf("[p2p] libp2p node started. ID: %s", n.host.ID())
	for _, addr := range n.host.Addrs() {
		log.Printf("[p2p] Listening on: %s/p2p/%s", addr, n.host.ID())
	}

	n.host.SetStreamHandler(SyncStreamProtocol, n.handleSyncStream)
	n.host.SetStreamHandler(PexStreamProtocol, n.handlePexStream)

	// Start parallel transaction verification workers.
	for i := 0; i < 8; i++ {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case item, ok := <-n.txChan:
					if !ok {
						return
					}
					if n.OnTxReceived != nil {
						err := n.OnTxReceived(item.pid, item.tx)
						if err != nil && n.rm != nil {
							n.rm.Penalize(item.pid, PenaltyInvalidSignature, err.Error())
						} else if err == nil && n.rm != nil {
							n.rm.Reward(item.pid, RewardValidTx)
						}
					}
				}
			}
		}()
	}

	// Setup local LAN mDNS discovery unless running strictly on loopback or explicitly disabled.
	n.syncMu.RLock()
	skipMDNS := n.loopbackOnly || n.mdnsDisabled
	n.syncMu.RUnlock()
	if !skipMDNS {
		mdnsService := mdns.NewMdnsService(n.host, DiscoveryServiceTag, &mdnsNotifee{h: n.host, rm: n.rm})
		if err := mdnsService.Start(); err != nil {
			log.Printf("[p2p] warning: mDNS discovery failed to start: %v", err)
		} else {
			n.syncMu.Lock()
			n.mdnsService = mdnsService
			n.syncMu.Unlock()
		}
	}

	var err error
	n.txTopic, err = n.pubsub.Join(TxTopic)
	if err != nil {
		return err
	}
	n.blockTopic, err = n.pubsub.Join(BlockTopic)
	if err != nil {
		return err
	}
	n.voteTopic, err = n.pubsub.Join(VoteTopic)
	if err != nil {
		return err
	}
	n.syncReqTopic, err = n.pubsub.Join(SyncReqTopic)
	if err != nil {
		return err
	}
	n.syncResTopic, err = n.pubsub.Join(SyncResTopic)
	if err != nil {
		return err
	}

	n.txSub, err = n.txTopic.Subscribe()
	if err != nil {
		return err
	}
	n.blockSub, err = n.blockTopic.Subscribe()
	if err != nil {
		return err
	}
	n.voteSub, err = n.voteTopic.Subscribe()
	if err != nil {
		return err
	}
	n.syncReqSub, err = n.syncReqTopic.Subscribe()
	if err != nil {
		return err
	}
	n.syncResSub, err = n.syncResTopic.Subscribe()
	if err != nil {
		return err
	}

	go n.handleTxSub(ctx)
	go n.handleBlockSub(ctx)
	go n.handleVoteSub(ctx)
	go n.handleSyncReqSub(ctx)
	go n.handleSyncResSub(ctx)
	go n.pexLoop(ctx)

	return nil
}

func writeFramedJSON(w io.Writer, maxLen int, v interface{}) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(payload) > maxLen {
		return fmt.Errorf("p2p framed payload %d exceeds limit %d", len(payload), maxLen)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload))) // #nosec G115 -- checked <= maxLen
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(payload)
	return err
}

func readFramedJSON(r io.Reader, maxLen int, out interface{}) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(hdr[:])
	if size == 0 || int(size) > maxLen {
		return fmt.Errorf("p2p framed message length %d outside (0, %d]", size, maxLen)
	}
	// Read incrementally via LimitReader rather than preallocating up to 16 MiB on unverified headers.
	buf, err := io.ReadAll(io.LimitReader(r, int64(size)))
	if err != nil {
		return err
	}
	if len(buf) != int(size) {
		return io.ErrUnexpectedEOF
	}
	return json.Unmarshal(buf, out)
}

func (n *Node) handleSyncStream(s network.Stream) {
	defer func() { _ = s.Close() }()
	remote := s.Conn().RemotePeer()
	if n.rm != nil && (!n.rm.AllowSync(remote) || n.rm.IsBanned(remote)) {
		if n.rm != nil {
			n.rm.Penalize(remote, PenaltySpam, "sync stream rate limit")
		}
		_ = s.Reset()
		return
	}
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	var req SyncReq
	if err := readFramedJSON(s, maxSyncStreamReqBytes, &req); err != nil {
		if n.rm != nil {
			n.rm.Penalize(remote, PenaltyInvalidTxFormat, "bad direct sync req")
		}
		return
	}
	if req.MaxCount == 0 || req.MaxCount > 128 {
		req.MaxCount = 128
	}

	n.syncMu.RLock()
	responder := n.syncResponder
	n.syncMu.RUnlock()

	var res SyncRes
	if responder != nil {
		res = responder(req)
	}
	_ = writeFramedJSON(s, maxSyncStreamRespBytes, res)
}

// RequestSync performs a rate-limited direct stream block fetch from one target peer,
// eliminating global GossipSub sync amplification.
func (n *Node) RequestSync(ctx context.Context, pid peer.ID, req SyncReq) (SyncRes, error) {
	if n.host == nil {
		return SyncRes{}, errors.New("p2p host not initialized")
	}
	if n.rm != nil && n.rm.IsBanned(pid) {
		return SyncRes{}, errors.New("target peer is banned")
	}
	sCtx, cancel := context.WithTimeout(ctx, streamIOTimeout)
	defer cancel()
	s, err := n.host.NewStream(sCtx, pid, SyncStreamProtocol)
	if err != nil {
		return SyncRes{}, err
	}
	defer func() { _ = s.Close() }()
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	if req.MaxCount == 0 || req.MaxCount > 128 {
		req.MaxCount = 128
	}
	if err := writeFramedJSON(s, maxSyncStreamReqBytes, req); err != nil {
		return SyncRes{}, err
	}
	var res SyncRes
	if err := readFramedJSON(s, maxSyncStreamRespBytes, &res); err != nil {
		return SyncRes{}, err
	}
	return res, nil
}

func (n *Node) handlePexStream(s network.Stream) {
	defer func() { _ = s.Close() }()
	remote := s.Conn().RemotePeer()
	if n.rm != nil && (!n.rm.AllowPex(remote) || n.rm.IsBanned(remote)) {
		_ = s.Reset()
		return
	}
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	var addrs []string
	for _, pid := range n.host.Network().Peers() {
		if pid == remote || (n.rm != nil && n.rm.IsBanned(pid)) {
			continue
		}
		for _, a := range n.host.Peerstore().Addrs(pid) {
			ip, err := manet.ToIP(a)
			if err != nil || ip == nil || ip.IsUnspecified() {
				continue
			}
			addrs = append(addrs, fmt.Sprintf("%s/p2p/%s", a.String(), pid.String()))
			break
		}
		if len(addrs) >= 32 {
			break
		}
	}
	_ = writeFramedJSON(s, maxPexStreamBytes, addrs)
}

// ExchangePeers queries a connected peer for known multiaddresses (Peer Exchange beyond LAN mDNS).
func (n *Node) ExchangePeers(ctx context.Context, pid peer.ID) ([]string, error) {
	if n.host == nil {
		return nil, errors.New("p2p host not initialized")
	}
	sCtx, cancel := context.WithTimeout(ctx, streamIOTimeout)
	defer cancel()
	s, err := n.host.NewStream(sCtx, pid, PexStreamProtocol)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	var addrs []string
	if err := readFramedJSON(s, maxPexStreamBytes, &addrs); err != nil {
		return nil, err
	}
	return addrs, nil
}

func (n *Node) pexLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			peers := n.host.Network().Peers()
			if len(peers) == 0 || len(peers) >= 16 {
				continue
			}
			discovered, err := n.ExchangePeers(ctx, peers[0])
			if err != nil {
				continue
			}
			for _, addr := range discovered {
				if n.PeerCount() >= 20 {
					break
				}
				cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				_ = n.Connect(cCtx, addr)
				cancel()
			}
		}
	}
}

// ConnectedPeers returns currently connected peer IDs.
func (n *Node) ConnectedPeers() []peer.ID {
	if n == nil || n.host == nil {
		return nil
	}
	return n.host.Network().Peers()
}

// BroadcastSyncReq gossips a sync request to the network (legacy fallback when direct streams have no peers).
func (n *Node) BroadcastSyncReq(ctx context.Context, req SyncReq) error {
	if n.syncReqTopic == nil {
		return nil
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return n.syncReqTopic.Publish(ctx, data)
}

// BroadcastSyncRes sends a bounded sync response when invoked directly.
func (n *Node) BroadcastSyncRes(ctx context.Context, res SyncRes) error {
	if n.syncResTopic == nil {
		return nil
	}
	data, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return n.syncResTopic.Publish(ctx, data)
}

// Connect dials an explicit multiaddress (e.g. /ip4/1.2.3.4/tcp/8765/p2p/<PeerID>).
func (n *Node) Connect(ctx context.Context, multiaddr string) error {
	addrInfo, err := peer.AddrInfoFromString(multiaddr)
	if err != nil {
		return err
	}
	if n.rm != nil && n.rm.IsBanned(addrInfo.ID) {
		return fmt.Errorf("peer %s is banned", addrInfo.ID)
	}
	return n.host.Connect(ctx, *addrInfo)
}

// PeerCount returns the number of connected libp2p peers.
func (n *Node) PeerCount() int {
	if n == nil || n.host == nil {
		return 0
	}
	return len(n.host.Network().Peers())
}

// ListenAddrs returns the node's listening multiaddresses, prioritizing loopback.
func (n *Node) ListenAddrs() []string {
	var loopback, other []string
	for _, addr := range n.host.Addrs() {
		full := fmt.Sprintf("%s/p2p/%s", addr.String(), n.host.ID().String())
		if strings.HasPrefix(addr.String(), "/ip4/127.0.0.1/") {
			loopback = append(loopback, full)
		} else {
			other = append(other, full)
		}
	}
	return append(loopback, other...)
}

// BroadcastTx gossips a transaction to the network.
func (n *Node) BroadcastTx(ctx context.Context, tx *core.Transaction) error {
	if n.txTopic == nil {
		return nil
	}
	if tx.Hash == [oenexaCrypto.HashSize]byte{} {
		tx.Hash = tx.ComputeHash()
	}
	n.markSeenTx(tx.Hash)

	data, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	return n.txTopic.Publish(ctx, data)
}

// BroadcastBlock gossips a block to the network.
func (n *Node) BroadcastBlock(ctx context.Context, blk *core.Block) error {
	if n.blockTopic == nil {
		return nil
	}
	n.markSeenBlock(blk.Hash)

	data, err := json.Marshal(blk)
	if err != nil {
		return err
	}
	return n.blockTopic.Publish(ctx, data)
}

func (n *Node) hasSeenTx(hash [oenexaCrypto.HashSize]byte) bool {
	n.seenMu.RLock()
	defer n.seenMu.RUnlock()
	_, ok := n.seenTxs[hash]
	return ok
}

func (n *Node) markSeenTx(hash [oenexaCrypto.HashSize]byte) {
	n.seenMu.Lock()
	defer n.seenMu.Unlock()
	if len(n.seenTxs) > 50_000 {
		now := time.Now()
		for k, t := range n.seenTxs {
			if now.Sub(t) > 5*time.Minute {
				delete(n.seenTxs, k)
			}
		}
		if len(n.seenTxs) > 50_000 {
			count := 0
			for k := range n.seenTxs {
				delete(n.seenTxs, k)
				count++
				if count > 25_000 {
					break
				}
			}
		}
	}
	n.seenTxs[hash] = time.Now()
}

func (n *Node) hasSeenBlock(hash [oenexaCrypto.HashSize]byte) bool {
	n.seenMu.RLock()
	defer n.seenMu.RUnlock()
	_, ok := n.seenBlocks[hash]
	return ok
}

func (n *Node) markSeenBlock(hash [oenexaCrypto.HashSize]byte) {
	n.seenMu.Lock()
	defer n.seenMu.Unlock()
	if len(n.seenBlocks) > 5_000 {
		now := time.Now()
		for k, t := range n.seenBlocks {
			if now.Sub(t) > 30*time.Minute {
				delete(n.seenBlocks, k)
			}
		}
		if len(n.seenBlocks) > 5_000 {
			count := 0
			for k := range n.seenBlocks {
				delete(n.seenBlocks, k)
				count++
				if count > 2_500 {
					break
				}
			}
		}
	}
	n.seenBlocks[hash] = time.Now()
}

// ErrBlockDeferred indicates that an incoming block is well-formed but cannot be
// processed yet (for example, it arrived before local catch-up). The P2P layer
// must neither reward nor penalize the peer, and must keep the block eligible for
// a later retry instead of caching its hash as already handled.
var ErrBlockDeferred = errors.New("block deferred")

// ProcessIncomingBlock validates an incoming block before adding its hash to the
// deduplication cache, preventing spoofed-signature censorship attacks.
func (n *Node) ProcessIncomingBlock(pid peer.ID, block *core.Block) error {
	if block == nil {
		return errors.New("nil block")
	}
	expectedHash := block.ComputeHash()
	if block.Hash == ([oenexaCrypto.HashSize]byte{}) {
		block.Hash = expectedHash
	} else if block.Hash != expectedHash {
		if n.rm != nil {
			n.rm.Penalize(pid, PenaltyInvalidBlock, "block hash mismatch")
		}
		return errors.New("block hash mismatch")
	}

	if n.hasSeenBlock(block.Hash) {
		return nil
	}

	if n.OnBlockReceived != nil {
		err := n.OnBlockReceived(pid, block)
		if errors.Is(err, ErrBlockDeferred) {
			// Not validated yet: do not penalize or reward, and do not mark seen.
			return nil
		}
		if err != nil {
			if n.rm != nil {
				n.rm.Penalize(pid, PenaltyInvalidBlock, err.Error())
			}
			return err
		}
		if n.rm != nil {
			n.rm.Reward(pid, RewardValidBlock)
		}
	}

	// Record block hash ONLY after consensus/proposal validation succeeds!
	n.markSeenBlock(block.Hash)
	return nil
}

func (n *Node) handleTxSub(ctx context.Context) {
	for {
		msg, err := n.txSub.Next(ctx)
		if err != nil {
			return
		}
		if msg.ReceivedFrom == n.host.ID() {
			continue
		}
		if n.rm != nil && (!n.rm.AllowMessage(msg.ReceivedFrom) || n.rm.IsBanned(msg.ReceivedFrom)) {
			if n.rm != nil && !n.rm.IsBanned(msg.ReceivedFrom) {
				n.rm.Penalize(msg.ReceivedFrom, PenaltySpam, "tx rate limit exceeded")
			}
			continue
		}
		if len(msg.Data) > 2*1024*1024 {
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltySpam, "tx packet too large")
			}
			continue
		}

		var tx core.Transaction
		if err := json.Unmarshal(msg.Data, &tx); err != nil {
			log.Printf("[p2p] failed to unmarshal tx: %v", err)
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltyInvalidTxFormat, "invalid json tx format")
			}
			continue
		}

		computedHash := tx.ComputeHash()
		if tx.Hash == [oenexaCrypto.HashSize]byte{} {
			tx.Hash = computedHash
		} else if tx.Hash != computedHash {
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltyInvalidTxFormat, "tx hash mismatch")
			}
			continue
		}

		if n.hasSeenTx(tx.Hash) {
			continue
		}
		if err := tx.ValidateForChain(n.effectiveChainID()); err != nil {
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltyInvalidSignature, err.Error())
			}
			continue
		}
		n.markSeenTx(tx.Hash)

		select {
		case n.txChan <- struct {
			pid peer.ID
			tx  *core.Transaction
		}{pid: msg.ReceivedFrom, tx: &tx}:
		default:
			log.Printf("[p2p] warning: tx worker queue full, dropped tx %x", tx.Hash[:4])
		}
	}
}

func (n *Node) handleBlockSub(ctx context.Context) {
	for {
		msg, err := n.blockSub.Next(ctx)
		if err != nil {
			return
		}
		if msg.ReceivedFrom == n.host.ID() {
			continue
		}
		if n.rm != nil && (!n.rm.AllowMessage(msg.ReceivedFrom) || n.rm.IsBanned(msg.ReceivedFrom)) {
			continue
		}
		if len(msg.Data) > 16*1024*1024 {
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltySpam, "block packet too large")
			}
			continue
		}

		var block core.Block
		if err := json.Unmarshal(msg.Data, &block); err != nil {
			log.Printf("[p2p] failed to unmarshal block: %v", err)
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltyInvalidTxFormat, "invalid json block format")
			}
			continue
		}

		_ = n.ProcessIncomingBlock(msg.ReceivedFrom, &block)
	}
}

func (n *Node) handleVoteSub(ctx context.Context) {
	for {
		msg, err := n.voteSub.Next(ctx)
		if err != nil {
			return
		}
		if msg.ReceivedFrom == n.host.ID() {
			continue
		}
		if n.rm != nil && (!n.rm.AllowMessage(msg.ReceivedFrom) || n.rm.IsBanned(msg.ReceivedFrom)) {
			continue
		}
		if len(msg.Data) > 64*1024 {
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltySpam, "vote packet too large")
			}
			continue
		}
		if n.OnVoteValidated != nil {
			if err := n.OnVoteValidated(msg.ReceivedFrom, msg.Data); err != nil && n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltyInvalidSignature, err.Error())
			}
		} else if n.OnVoteReceived != nil {
			n.OnVoteReceived(msg.Data)
		}
	}
}

// BroadcastVote gossips a consensus vote.
func (n *Node) BroadcastVote(ctx context.Context, voteData []byte) error {
	if n.voteTopic == nil {
		return nil
	}
	return n.voteTopic.Publish(ctx, voteData)
}

func (n *Node) handleSyncReqSub(ctx context.Context) {
	for {
		msg, err := n.syncReqSub.Next(ctx)
		if err != nil {
			return
		}
		if msg.ReceivedFrom == n.host.ID() {
			continue
		}
		if n.rm != nil && (!n.rm.AllowSync(msg.ReceivedFrom) || n.rm.IsBanned(msg.ReceivedFrom)) {
			if n.rm != nil && !n.rm.IsBanned(msg.ReceivedFrom) {
				n.rm.Penalize(msg.ReceivedFrom, PenaltySpam, "pubsub syncreq rate limit")
			}
			continue
		}
		if len(msg.Data) > 16*1024 {
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltySpam, "sync req packet too large")
			}
			continue
		}

		var req SyncReq
		if err := json.Unmarshal(msg.Data, &req); err != nil {
			continue
		}
		if n.OnSyncReq != nil {
			n.OnSyncReq(req)
		}
	}
}

func (n *Node) handleSyncResSub(ctx context.Context) {
	for {
		msg, err := n.syncResSub.Next(ctx)
		if err != nil {
			return
		}
		if msg.ReceivedFrom == n.host.ID() {
			continue
		}
		if n.rm != nil && (!n.rm.AllowMessage(msg.ReceivedFrom) || n.rm.IsBanned(msg.ReceivedFrom)) {
			continue
		}
		if len(msg.Data) > 16*1024*1024 {
			if n.rm != nil {
				n.rm.Penalize(msg.ReceivedFrom, PenaltySpam, "sync res packet too large")
			}
			continue
		}

		var res SyncRes
		if err := json.Unmarshal(msg.Data, &res); err != nil {
			continue
		}
		if n.OnSyncRes != nil {
			n.OnSyncRes(res)
		}
	}
}

// Close shuts down mDNS discovery and the underlying libp2p host, releasing sockets.
func (n *Node) Close() error {
	if n == nil {
		return nil
	}
	n.syncMu.Lock()
	m := n.mdnsService
	n.mdnsService = nil
	n.syncMu.Unlock()
	if m != nil {
		_ = m.Close()
	}
	if n.host != nil {
		return n.host.Close()
	}
	return nil
}

// Ensure net package import stays used if needed by future IP helpers.
var _ = net.IPv4len
