package p2p

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/discovery/mdns"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"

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

// NewNode creates a libp2p node with active ConnectionGater anti-Sybil/eclipse defense.
func NewNode(local *Identity, listenPort int) (*Node, error) {
	return NewNodeWithOptions(local, NodeOptions{ListenPort: listenPort})
}

// NewNodeWithOptions creates a libp2p node with WAN NAT/relay/external-address configuration.
func NewNodeWithOptions(local *Identity, opts NodeOptions) (*Node, error) {
	if local == nil {
		return nil, errors.New("p2p identity cannot be nil")
	}
	seed := oenexaCrypto.Hash256(local.PrivateKey)
	edKey := ed25519.NewKeyFromSeed(seed[:32])

	privKey, err := crypto.UnmarshalEd25519PrivateKey(edKey)
	if err != nil {
		return nil, fmt.Errorf("failed to generate libp2p key: %w", err)
	}

	listenHost := "0.0.0.0"
	loopbackOnly := false
	trimmed := strings.TrimSpace(local.ListenAddr)
	if strings.HasPrefix(trimmed, "127.0.0.1:") || trimmed == "127.0.0.1" ||
		strings.HasPrefix(trimmed, "localhost:") || trimmed == "localhost" {
		listenHost = "127.0.0.1"
		loopbackOnly = true
	}
	listenAddr := fmt.Sprintf("/ip4/%s/tcp/%d", listenHost, opts.ListenPort)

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

	wanOpts, err := buildWANLibp2pOptions(opts, loopbackOnly)
	if err != nil {
		return nil, err
	}
	hostOpts := []libp2p.Option{
		libp2p.ListenAddrStrings(listenAddr),
		libp2p.Identity(privKey),
		libp2p.DefaultTransports,
		libp2p.DefaultSecurity,
		libp2p.DefaultMuxers,
		libp2p.ConnectionManager(cm),
		libp2p.ConnectionGater(gater),
	}
	hostOpts = append(hostOpts, wanOpts...)

	h, err := libp2p.New(hostOpts...)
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
	if err := n.registerTopicValidators(); err != nil {
		_ = h.Close()
		return nil, err
	}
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

// ConnectedPeers returns currently connected peer IDs.
func (n *Node) ConnectedPeers() []peer.ID {
	if n == nil || n.host == nil {
		return nil
	}
	return n.host.Network().Peers()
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
