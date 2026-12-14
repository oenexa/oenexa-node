package p2p

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/routing"
	ma "github.com/multiformats/go-multiaddr"
)

type dhtRPCMsg struct {
	Op         string   `json:"op"` // "find_node" | "announce" | "get_peers"
	TargetPeer string   `json:"target_peer,omitempty"`
	Rendezvous string   `json:"rendezvous,omitempty"`
	SelfAddrs  []string `json:"self_addrs,omitempty"`
}

type dhtRPCResp struct {
	Closest []string `json:"closest,omitempty"`
	Peers   []string `json:"peers,omitempty"`
}

func (svc *dhtService) FindPeer(ctx context.Context, target peer.ID) (peer.AddrInfo, error) {
	svc.mu.Lock()
	h := svc.host
	tbl := svc.table
	closed := svc.closed
	svc.mu.Unlock()
	if closed || h == nil || tbl == nil {
		return peer.AddrInfo{}, routing.ErrNotFound
	}
	if addrs := h.Peerstore().Addrs(target); len(addrs) > 0 {
		filtered := filterPeerAddrInfo(peer.AddrInfo{ID: target, Addrs: addrs}, svc.loopbackOnly)
		if len(filtered.Addrs) > 0 {
			return filtered, nil
		}
	}

	svc.seedFromHost()
	queried := make(map[peer.ID]bool)
	for hop := 0; hop < 4; hop++ {
		candidates := tbl.ClosestPeers(target, dhtAlpha*2)
		progressed := 0
		for _, c := range candidates {
			if queried[c.ID] || c.ID == h.ID() || (svc.node.rm != nil && svc.node.rm.IsBanned(c.ID)) {
				continue
			}
			queried[c.ID] = true
			progressed++
			resp, err := svc.sendDHTRequest(ctx, c.ID, dhtRPCMsg{
				Op:         "find_node",
				TargetPeer: target.String(),
			})
			if err != nil {
				continue
			}
			now := time.Now()
			for _, raw := range resp.Closest {
				info, pErr := peer.AddrInfoFromString(raw)
				if pErr != nil || (svc.node.rm != nil && svc.node.rm.IsBanned(info.ID)) {
					continue
				}
				filtered := filterPeerAddrInfo(*info, svc.loopbackOnly)
				if len(filtered.Addrs) == 0 {
					continue
				}
				tbl.Upsert(filtered, now)
				if filtered.ID == target {
					return filtered, nil
				}
			}
			if progressed >= dhtAlpha {
				break
			}
		}
		if progressed == 0 {
			break
		}
	}
	return peer.AddrInfo{}, routing.ErrNotFound
}

func (svc *dhtService) sendDHTRequest(ctx context.Context, pid peer.ID, req dhtRPCMsg) (dhtRPCResp, error) {
	svc.mu.Lock()
	h := svc.host
	protoID := svc.protoID
	svc.mu.Unlock()
	if h == nil {
		return dhtRPCResp{}, errors.New("dht host uninitialized")
	}
	sCtx, cancel := context.WithTimeout(ctx, streamIOTimeout)
	defer cancel()
	s, err := h.NewStream(sCtx, pid, protoID)
	if err != nil {
		return dhtRPCResp{}, err
	}
	defer func() { _ = s.Close() }()
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	if err := writeFramedJSON(s, maxDHTStreamBytes, req); err != nil {
		return dhtRPCResp{}, err
	}
	var resp dhtRPCResp
	if err := readFramedJSON(s, maxDHTStreamBytes, &resp); err != nil {
		return dhtRPCResp{}, err
	}
	return resp, nil
}

func (n *Node) handleDHTStream(s network.Stream) {
	defer func() { _ = s.Close() }()
	svc := n.dhtSvc
	if svc == nil {
		_ = s.Reset()
		return
	}
	svc.mu.Lock()
	mode := svc.mode
	tbl := svc.table
	closed := svc.closed
	svc.mu.Unlock()
	if closed || tbl == nil || mode == DHTModeClient {
		_ = s.Reset()
		return
	}

	remote := s.Conn().RemotePeer()
	if n.rm != nil {
		if n.rm.IsBanned(remote) {
			tbl.Remove(remote)
			_ = s.Reset()
			return
		}
		if !n.rm.AllowMessage(remote) {
			_ = s.Reset()
			return
		}
	}
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	var req dhtRPCMsg
	if err := readFramedJSON(s, maxDHTStreamBytes, &req); err != nil {
		if n.rm != nil {
			n.rm.Penalize(remote, PenaltyInvalidTxFormat, "malformed dht request")
		}
		return
	}

	now := time.Now()
	// Bind peer record strictly to libp2p Noise remote peer ID (never caller-spoofed IDs).
	remoteAddrs := collectVerifiedRemoteAddrs(s, req.SelfAddrs, remote, svc.loopbackOnly)
	remoteInfo := peer.AddrInfo{ID: remote, Addrs: remoteAddrs}
	tbl.Upsert(remoteInfo, now)

	var resp dhtRPCResp
	switch req.Op {
	case "find_node":
		target := remote
		if parsed, err := peer.Decode(strings.TrimSpace(req.TargetPeer)); err == nil {
			target = parsed
		}
		for _, ci := range tbl.ClosestPeers(target, dhtK) {
			if n.rm != nil && n.rm.IsBanned(ci.ID) {
				continue
			}
			resp.Closest = append(resp.Closest, addrInfoToStrings(ci)...)
		}
	case "announce":
		tbl.RegisterRendezvous(req.Rendezvous, remoteInfo, now)
		for _, pi := range tbl.QueryRendezvous(req.Rendezvous, remote, dhtK, now) {
			if n.rm == nil || !n.rm.IsBanned(pi.ID) {
				resp.Peers = append(resp.Peers, addrInfoToStrings(pi)...)
			}
		}
		for _, ci := range tbl.ClosestPeers(remote, dhtK) {
			if n.rm == nil || !n.rm.IsBanned(ci.ID) {
				resp.Closest = append(resp.Closest, addrInfoToStrings(ci)...)
			}
		}
	case "get_peers":
		for _, pi := range tbl.QueryRendezvous(req.Rendezvous, remote, dhtK, now) {
			if n.rm == nil || !n.rm.IsBanned(pi.ID) {
				resp.Peers = append(resp.Peers, addrInfoToStrings(pi)...)
			}
		}
		for _, ci := range tbl.ClosestPeers(remote, dhtK) {
			if n.rm == nil || !n.rm.IsBanned(ci.ID) {
				resp.Closest = append(resp.Closest, addrInfoToStrings(ci)...)
			}
		}
	default:
		return
	}
	_ = writeFramedJSON(s, maxDHTStreamBytes, resp)
}

func collectVerifiedRemoteAddrs(s network.Stream, announced []string, expectedID peer.ID, loopbackOnly bool) []ma.Multiaddr {
	var out []ma.Multiaddr
	if ra := s.Conn().RemoteMultiaddr(); ra != nil && isValidIPMultiaddr(ra, loopbackOnly) {
		out = append(out, ra)
	}
	for _, raw := range announced {
		info, err := peer.AddrInfoFromString(raw)
		if err != nil || info.ID != expectedID {
			continue
		}
		for _, a := range info.Addrs {
			if isValidIPMultiaddr(a, loopbackOnly) {
				out = append(out, a)
			}
		}
	}
	return out
}

func filterPeerAddrInfo(pi peer.AddrInfo, loopbackOnly bool) peer.AddrInfo {
	out := peer.AddrInfo{ID: pi.ID}
	for _, a := range pi.Addrs {
		if isValidIPMultiaddr(a, loopbackOnly) {
			out.Addrs = append(out.Addrs, a)
		}
	}
	return out
}
