package p2p

import (
	"crypto/sha256"
	"math/bits"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

const (
	dhtBucketCount  = 256
	dhtK            = 16
	dhtAlpha        = 3
	maxDHTNSRecords = 256
	dhtRecordTTL    = 5 * time.Minute
)

type dhtPeerEntry struct {
	ID       peer.ID
	KadID    [32]byte
	Addrs    []string
	LastSeen time.Time
}

type kademliaTable struct {
	mu           sync.RWMutex
	selfID       peer.ID
	selfKadID    [32]byte
	prefix       string
	loopbackOnly bool
	buckets      [dhtBucketCount][]*dhtPeerEntry
	nsRecords    map[string]map[peer.ID]*dhtPeerEntry
}

func newKademliaTable(selfID peer.ID, prefix string, loopbackOnly bool) *kademliaTable {
	return &kademliaTable{
		selfID:       selfID,
		selfKadID:    computeKadID(prefix, selfID),
		prefix:       prefix,
		loopbackOnly: loopbackOnly,
		nsRecords:    make(map[string]map[peer.ID]*dhtPeerEntry),
	}
}

func computeKadID(prefix string, id peer.ID) [32]byte {
	return sha256.Sum256([]byte(prefix + ":" + string(id)))
}

func xorDistance(a, b [32]byte) [32]byte {
	var out [32]byte
	for i := 0; i < 32; i++ {
		out[i] = a[i] ^ b[i]
	}
	return out
}

func lessXOR(a, b [32]byte) bool {
	for i := 0; i < 32; i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func commonPrefixLen(a, b [32]byte) int {
	for i := 0; i < 32; i++ {
		diff := a[i] ^ b[i]
		if diff != 0 {
			return i*8 + bits.LeadingZeros8(diff)
		}
	}
	return 255
}

func (kt *kademliaTable) bucketIdx(kadID [32]byte) int {
	cpl := commonPrefixLen(kt.selfKadID, kadID)
	if cpl >= dhtBucketCount {
		return dhtBucketCount - 1
	}
	return cpl
}

func (kt *kademliaTable) filterAddrStrings(addrs []ma.Multiaddr) []string {
	seen := make(map[string]bool, len(addrs))
	var out []string
	for _, a := range addrs {
		ip, err := manet.ToIP(a)
		if err != nil {
			if !kt.loopbackOnly && !seen[a.String()] {
				seen[a.String()] = true
				out = append(out, a.String())
			}
			continue
		}
		if pexAllowedIP(ip, kt.loopbackOnly) && !seen[a.String()] {
			seen[a.String()] = true
			out = append(out, a.String())
		}
	}
	return out
}

func (kt *kademliaTable) Upsert(pi peer.AddrInfo, now time.Time) {
	if pi.ID == "" || pi.ID == kt.selfID {
		return
	}
	addrStrs := kt.filterAddrStrings(pi.Addrs)
	if len(addrStrs) == 0 {
		return
	}
	kadID := computeKadID(kt.prefix, pi.ID)
	bIdx := kt.bucketIdx(kadID)

	kt.mu.Lock()
	defer kt.mu.Unlock()

	bucket := kt.buckets[bIdx]
	for i, existing := range bucket {
		if existing.ID == pi.ID {
			existing.Addrs = mergeUniqueStrings(addrStrs, existing.Addrs, 8)
			existing.LastSeen = now
			// Move freshest peer to tail.
			copy(bucket[i:], bucket[i+1:])
			bucket[len(bucket)-1] = existing
			kt.buckets[bIdx] = bucket
			return
		}
	}

	entry := &dhtPeerEntry{
		ID:       pi.ID,
		KadID:    kadID,
		Addrs:    addrStrs,
		LastSeen: now,
	}
	if len(bucket) < dhtK {
		kt.buckets[bIdx] = append(bucket, entry)
		return
	}
	// Evict stale oldest entry if past TTL, preserving long-lived honest peers against bucket flooding.
	if now.Sub(bucket[0].LastSeen) > dhtRecordTTL {
		copy(bucket, bucket[1:])
		bucket[len(bucket)-1] = entry
		kt.buckets[bIdx] = bucket
	}
}

func (kt *kademliaTable) Remove(id peer.ID) {
	if id == "" {
		return
	}
	bIdx := kt.bucketIdx(computeKadID(kt.prefix, id))
	kt.mu.Lock()
	defer kt.mu.Unlock()
	bucket := kt.buckets[bIdx]
	for i, e := range bucket {
		if e.ID == id {
			kt.buckets[bIdx] = append(bucket[:i], bucket[i+1:]...)
			break
		}
	}
	for ns, peers := range kt.nsRecords {
		delete(peers, id)
		if len(peers) == 0 {
			delete(kt.nsRecords, ns)
		}
	}
}

func (kt *kademliaTable) Size() int {
	kt.mu.RLock()
	defer kt.mu.RUnlock()
	total := 0
	for i := range kt.buckets {
		total += len(kt.buckets[i])
	}
	return total
}

func (kt *kademliaTable) ClosestPeers(target peer.ID, limit int) []peer.AddrInfo {
	if limit <= 0 || limit > dhtK {
		limit = dhtK
	}
	targetKad := computeKadID(kt.prefix, target)

	kt.mu.RLock()
	type candidate struct {
		entry *dhtPeerEntry
		dist  [32]byte
	}
	var all []candidate
	for i := range kt.buckets {
		for _, e := range kt.buckets[i] {
			all = append(all, candidate{entry: e, dist: xorDistance(e.KadID, targetKad)})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		return lessXOR(all[i].dist, all[j].dist)
	})
	if len(all) > limit {
		all = all[:limit]
	}
	out := make([]peer.AddrInfo, 0, len(all))
	for _, c := range all {
		if ai := entryToAddrInfo(c.entry); ai.ID != "" {
			out = append(out, ai)
		}
	}
	kt.mu.RUnlock()
	return out
}

func (kt *kademliaTable) RegisterRendezvous(ns string, pi peer.AddrInfo, now time.Time) {
	ns = strings.TrimSpace(ns)
	if ns == "" || pi.ID == "" || pi.ID == kt.selfID {
		return
	}
	addrStrs := kt.filterAddrStrings(pi.Addrs)
	if len(addrStrs) == 0 {
		return
	}
	kt.mu.Lock()
	defer kt.mu.Unlock()
	if kt.nsRecords[ns] == nil {
		kt.nsRecords[ns] = make(map[peer.ID]*dhtPeerEntry)
	}
	m := kt.nsRecords[ns]
	for k, e := range m {
		if now.Sub(e.LastSeen) > dhtRecordTTL {
			delete(m, k)
		}
	}
	if existing, ok := m[pi.ID]; ok {
		existing.Addrs = mergeUniqueStrings(addrStrs, existing.Addrs, 8)
		existing.LastSeen = now
		return
	}
	if len(m) >= maxDHTNSRecords {
		var oldestID peer.ID
		var oldestAt time.Time
		first := true
		for k, e := range m {
			if first || e.LastSeen.Before(oldestAt) {
				oldestID = k
				oldestAt = e.LastSeen
				first = false
			}
		}
		if !first {
			delete(m, oldestID)
		}
	}
	m[pi.ID] = &dhtPeerEntry{
		ID:       pi.ID,
		KadID:    computeKadID(kt.prefix, pi.ID),
		Addrs:    addrStrs,
		LastSeen: now,
	}
}

func (kt *kademliaTable) QueryRendezvous(ns string, exclude peer.ID, limit int, now time.Time) []peer.AddrInfo {
	if limit <= 0 || limit > dhtK {
		limit = dhtK
	}
	kt.mu.RLock()
	defer kt.mu.RUnlock()
	m := kt.nsRecords[ns]
	if len(m) == 0 {
		return nil
	}
	var out []peer.AddrInfo
	for id, e := range m {
		if id == exclude || now.Sub(e.LastSeen) > dhtRecordTTL {
			continue
		}
		if ai := entryToAddrInfo(e); ai.ID != "" {
			out = append(out, ai)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func entryToAddrInfo(e *dhtPeerEntry) peer.AddrInfo {
	if e == nil || len(e.Addrs) == 0 {
		return peer.AddrInfo{}
	}
	info := peer.AddrInfo{ID: e.ID}
	for _, s := range e.Addrs {
		if m, err := ma.NewMultiaddr(s); err == nil {
			info.Addrs = append(info.Addrs, m)
		}
	}
	return info
}

func addrInfoToStrings(pi peer.AddrInfo) []string {
	out := make([]string, 0, len(pi.Addrs))
	for _, a := range pi.Addrs {
		out = append(out, a.String()+"/p2p/"+pi.ID.String())
	}
	return out
}

func mergeUniqueStrings(primary, secondary []string, capLen int) []string {
	seen := make(map[string]bool, len(primary)+len(secondary))
	var out []string
	for _, list := range [][]string{primary, secondary} {
		for _, s := range list {
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
				if capLen > 0 && len(out) >= capLen {
					return out
				}
			}
		}
	}
	return out
}

func isValidIPMultiaddr(a ma.Multiaddr, loopbackOnly bool) bool {
	ip, err := manet.ToIP(a)
	if err != nil {
		return !loopbackOnly
	}
	return ip != nil && ip.To16() != nil && pexAllowedIP(ip, loopbackOnly) && !net.IPv4zero.Equal(ip)
}
