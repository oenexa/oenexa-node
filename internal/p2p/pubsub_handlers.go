package p2p

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/oenexa/oenexa/internal/core"
	oenexaCrypto "github.com/oenexa/oenexa/internal/crypto"
)

func (n *Node) registerTopicValidators() error {
	limits := []struct {
		topic    string
		maxBytes int
	}{
		{TxTopic, 2 * 1024 * 1024},
		{BlockTopic, 16 * 1024 * 1024},
		{VoteTopic, 64 * 1024},
		{SyncReqTopic, 16 * 1024},
		{SyncResTopic, 16 * 1024 * 1024},
	}
	for _, lim := range limits {
		maxBytes := lim.maxBytes
		err := n.pubsub.RegisterTopicValidator(lim.topic, func(_ context.Context, pid peer.ID, msg *pubsub.Message) pubsub.ValidationResult {
			if msg == nil {
				return pubsub.ValidationReject
			}
			if pid == n.host.ID() || msg.ReceivedFrom == n.host.ID() {
				return pubsub.ValidationAccept
			}
			if n.rm != nil && (n.rm.IsBanned(pid) || n.rm.IsBanned(msg.ReceivedFrom)) {
				return pubsub.ValidationReject
			}
			if len(msg.Data) == 0 || len(msg.Data) > maxBytes || !json.Valid(msg.Data) {
				return pubsub.ValidationReject
			}
			return pubsub.ValidationAccept
		})
		if err != nil {
			return err
		}
	}
	return nil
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
				// Use relay-safe penalty (50) rather than 1-shot banning honest mesh neighbors
				// that forwarded an upstream invalid block; two offenses still ban.
				n.rm.Penalize(pid, PenaltyInvalidSignature, err.Error())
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
