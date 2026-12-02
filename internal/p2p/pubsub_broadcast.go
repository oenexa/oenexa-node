package p2p

import (
	"context"
	"encoding/json"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	oenexaCrypto "github.com/oenexa/oenexa/internal/crypto"
)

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

// BroadcastVote gossips a consensus vote.
func (n *Node) BroadcastVote(ctx context.Context, voteData []byte) error {
	if n.voteTopic == nil {
		return nil
	}
	return n.voteTopic.Publish(ctx, voteData)
}
