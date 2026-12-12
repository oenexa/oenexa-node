package p2p

import (
	"log"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
)

const (
	// BaseReputation is the starting reputation for a new peer.
	BaseReputation = 100
	// BanThreshold is the score at or below which a peer is banned.
	BanThreshold = 0

	// Penalties
	PenaltyInvalidSignature = 50
	PenaltyInvalidBlock     = 100
	PenaltyInvalidTxFormat  = 20
	PenaltySpam             = 10

	// Rewards
	RewardValidBlock = 5
	RewardValidTx    = 1

	maxTrackedPeers = 10_000
	rateWindow      = 5 * time.Second
	maxMsgsPerWin   = 200
	syncMinInterval = 200 * time.Millisecond
)

type PeerReputation struct {
	Score       int
	BannedUntil time.Time
	LastSeen    time.Time
	WindowStart time.Time
	WindowCount int
	LastSyncAt  time.Time
	LastPexAt   time.Time
}

// ReputationManager tracks bounded peer reputations and rate limits to protect
// against Sybil, spam, and Eclipse attacks.
type ReputationManager struct {
	mu    sync.RWMutex
	peers map[peer.ID]*PeerReputation
	node  *Node
}

// NewReputationManager creates a new reputation manager.
func NewReputationManager(n *Node) *ReputationManager {
	return &ReputationManager{
		peers: make(map[peer.ID]*PeerReputation),
		node:  n,
	}
}

func (rm *ReputationManager) getOrCreateLocked(p peer.ID) *PeerReputation {
	now := time.Now()
	rep, exists := rm.peers[p]
	if !exists {
		if len(rm.peers) >= maxTrackedPeers {
			rm.pruneLocked(now)
		}
		rep = &PeerReputation{Score: BaseReputation, LastSeen: now, WindowStart: now}
		rm.peers[p] = rep
	} else {
		rep.LastSeen = now
	}
	return rep
}

func (rm *ReputationManager) pruneLocked(now time.Time) {
	// First prune unbanned stale entries; keep active bans where possible.
	for k, rep := range rm.peers {
		if now.After(rep.BannedUntil) && now.Sub(rep.LastSeen) > time.Minute {
			delete(rm.peers, k)
		}
	}
	for len(rm.peers) >= maxTrackedPeers {
		var oldestID peer.ID
		var oldestTime time.Time
		foundUnbanned := false
		for k, rep := range rm.peers {
			if !now.Before(rep.BannedUntil) {
				if !foundUnbanned || rep.LastSeen.Before(oldestTime) {
					oldestID = k
					oldestTime = rep.LastSeen
					foundUnbanned = true
				}
			}
		}
		if foundUnbanned {
			delete(rm.peers, oldestID)
			continue
		}
		// All tracked peers are actively banned — evict only the soonest-expiring ban.
		var evictID peer.ID
		var earliestExpiry time.Time
		found := false
		for k, rep := range rm.peers {
			if !found || rep.BannedUntil.Before(earliestExpiry) {
				evictID = k
				earliestExpiry = rep.BannedUntil
				found = true
			}
		}
		if found {
			delete(rm.peers, evictID)
		} else {
			break
		}
	}
}

// AllowMessage enforces per-peer fixed-window rate limits for pubsub/stream messages.
func (rm *ReputationManager) AllowMessage(p peer.ID) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	now := time.Now()
	rep := rm.getOrCreateLocked(p)
	if now.Before(rep.BannedUntil) {
		return false
	}
	if rep.WindowStart.IsZero() || now.Sub(rep.WindowStart) >= rateWindow {
		rep.WindowStart = now
		rep.WindowCount = 0
	}
	rep.WindowCount++
	return rep.WindowCount <= maxMsgsPerWin
}

// AllowSync enforces per-peer cooldown for direct block sync stream requests.
func (rm *ReputationManager) AllowSync(p peer.ID) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	now := time.Now()
	rep := rm.getOrCreateLocked(p)
	if now.Before(rep.BannedUntil) {
		return false
	}
	if !rep.LastSyncAt.IsZero() && now.Sub(rep.LastSyncAt) < syncMinInterval {
		return false
	}
	rep.LastSyncAt = now
	return true
}

// AllowPex enforces per-peer cooldown for peer-exchange stream requests.
func (rm *ReputationManager) AllowPex(p peer.ID) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	now := time.Now()
	rep := rm.getOrCreateLocked(p)
	if now.Before(rep.BannedUntil) {
		return false
	}
	if !rep.LastPexAt.IsZero() && now.Sub(rep.LastPexAt) < syncMinInterval {
		return false
	}
	rep.LastPexAt = now
	return true
}

// Penalize reduces a peer's reputation score. If it drops at or below BanThreshold,
// the peer is disconnected and banned for 24 hours.
func (rm *ReputationManager) Penalize(p peer.ID, penalty int, reason string) {
	rm.mu.Lock()
	rep := rm.getOrCreateLocked(p)
	rep.Score -= penalty
	now := time.Now()
	log.Printf("[p2p] Penalized peer %s by %d for %s (Score: %d)", p.String(), penalty, reason, rep.Score)

	shouldDisconnect := false
	if rep.Score <= BanThreshold && now.After(rep.BannedUntil) {
		log.Printf("[p2p] Banning peer %s for 24 hours due to low reputation", p.String())
		rep.BannedUntil = now.Add(24 * time.Hour)
		shouldDisconnect = true
	}
	rm.mu.Unlock()

	if shouldDisconnect && rm.node != nil && rm.node.host != nil {
		_ = rm.node.host.Network().ClosePeer(p)
	}
}

// Reward increases a peer's reputation score, up to a maximum.
func (rm *ReputationManager) Reward(p peer.ID, reward int) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	rep := rm.getOrCreateLocked(p)
	rep.Score += reward
	if rep.Score > 200 {
		rep.Score = 200
	}
}

// IsBanned checks if a peer is currently serving a ban.
func (rm *ReputationManager) IsBanned(p peer.ID) bool {
	rm.mu.RLock()
	defer rm.mu.RUnlock()

	rep, exists := rm.peers[p]
	if !exists {
		return false
	}
	return time.Now().Before(rep.BannedUntil)
}

// Count returns the number of currently tracked peers in the reputation table.
func (rm *ReputationManager) Count() int {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	return len(rm.peers)
}
