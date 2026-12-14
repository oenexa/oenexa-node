package p2p

import "github.com/libp2p/go-libp2p/core/peer"

// BlockPeer severs active connections to p and rejects future dials/handshakes from p
// until UnblockPeer is called (used by operator firewall controls and partition tests).
func (n *Node) BlockPeer(p peer.ID) {
	if n == nil || p == "" {
		return
	}
	n.syncMu.Lock()
	if n.blockedPeers == nil {
		n.blockedPeers = make(map[peer.ID]bool)
	}
	n.blockedPeers[p] = true
	n.syncMu.Unlock()

	if n.host != nil {
		_ = n.host.Network().ClosePeer(p)
	}
}

// UnblockPeer lifts an active peer firewall block placed by BlockPeer.
func (n *Node) UnblockPeer(p peer.ID) {
	if n == nil || p == "" {
		return
	}
	n.syncMu.Lock()
	delete(n.blockedPeers, p)
	n.syncMu.Unlock()
}

// IsPeerBlocked returns true when p is currently blocked by the node's peer firewall.
func (n *Node) IsPeerBlocked(p peer.ID) bool {
	if n == nil || p == "" {
		return false
	}
	n.syncMu.RLock()
	defer n.syncMu.RUnlock()
	return n.blockedPeers[p]
}
