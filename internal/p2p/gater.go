package p2p

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/libp2p/go-libp2p/core/control"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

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
