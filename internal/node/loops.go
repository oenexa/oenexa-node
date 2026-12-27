package node

import (
	"context"
	"log"
	"time"

	"github.com/oenexa/oenexa/internal/metrics"
)

func (n *Node) bootstrapLoop(ctx context.Context) {
	dial := func() {
		for _, target := range n.cfg.P2P.BootstrapPeers {
			if ctx.Err() != nil {
				return
			}
			dCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := n.p2pNode.Connect(dCtx, target)
			cancel()
			if err != nil {
				log.Printf("[p2p] bootstrap %s failed: %v", target, err)
			} else {
				n.p2pNode.TriggerDHTDiscovery(ctx)
			}
		}
	}
	dial()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if n.p2pNode.PeerCount() == 0 {
				dial()
			}
		}
	}
}

func (n *Node) telemetryLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if n.engine != nil {
				metrics.ConsensusRound.Set(float64(n.engine.Round()))
			}
			if n.p2pNode != nil {
				metrics.PeerCount.Set(float64(n.p2pNode.PeerCount()))
			}
			if n.pool != nil {
				metrics.MempoolSize.Set(float64(n.pool.Len()))
			}
		}
	}
}
