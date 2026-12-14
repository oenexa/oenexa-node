package p2p

import "github.com/oenexa/oenexa/internal/core"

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
