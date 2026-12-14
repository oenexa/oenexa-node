package p2p

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

func pexAllowedIP(ip net.IP, loopbackOnly bool) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if loopbackOnly {
		return true
	}
	return !ip.IsLoopback() && !ip.IsPrivate()
}

func pexAllowedMultiaddr(raw string, loopbackOnly bool) bool {
	m, err := ma.NewMultiaddr(raw)
	if err != nil {
		return false
	}
	ip, err := manet.ToIP(m)
	if err != nil {
		return false
	}
	return pexAllowedIP(ip, loopbackOnly)
}

type snapshotEnvelope struct {
	Data []byte `json:"data"`
}

func (n *Node) registerStreamHandlers() {
	n.host.SetStreamHandler(SyncStreamProtocol, n.handleSyncStream)
	n.host.SetStreamHandler(SnapshotStreamProtocol, n.handleSnapshotStream)
	n.host.SetStreamHandler(PexStreamProtocol, n.handlePexStream)
}

// SetSyncResponder sets the callback used to serve direct /oenexa/sync/1.0.0 stream requests.
func (n *Node) SetSyncResponder(fn func(SyncReq) SyncRes) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	n.syncResponder = fn
}

// SetSnapshotResponder registers the callback producing serialized state snapshots.
func (n *Node) SetSnapshotResponder(fn func() ([]byte, error)) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	n.snapshotResponder = fn
}

func (n *Node) handleSnapshotStream(s network.Stream) {
	defer func() { _ = s.Close() }()
	remote := s.Conn().RemotePeer()
	if n.rm != nil && (!n.rm.AllowSync(remote) || n.rm.IsBanned(remote)) {
		_ = s.Reset()
		return
	}
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	n.syncMu.RLock()
	responder := n.snapshotResponder
	n.syncMu.RUnlock()

	var env snapshotEnvelope
	if responder != nil {
		if data, err := responder(); err == nil && len(data) > 0 {
			env.Data = data
		}
	}
	_ = writeFramedJSON(s, maxSnapshotStreamBytes, env)
}

// RequestSnapshot fetches a serialized tip state snapshot over SnapshotStreamProtocol.
func (n *Node) RequestSnapshot(ctx context.Context, pid peer.ID) ([]byte, error) {
	if n.host == nil {
		return nil, errors.New("p2p host not initialized")
	}
	if n.rm != nil && n.rm.IsBanned(pid) {
		return nil, errors.New("target peer is banned")
	}
	sCtx, cancel := context.WithTimeout(ctx, streamIOTimeout)
	defer cancel()
	s, err := n.host.NewStream(sCtx, pid, SnapshotStreamProtocol)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	var env snapshotEnvelope
	if err := readFramedJSON(s, maxSnapshotStreamBytes, &env); err != nil {
		return nil, err
	}
	if len(env.Data) == 0 {
		return nil, errors.New("peer returned empty snapshot")
	}
	return env.Data, nil
}

func writeFramedJSON(w io.Writer, maxLen int, v interface{}) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(payload) > maxLen {
		return fmt.Errorf("p2p framed payload %d exceeds limit %d", len(payload), maxLen)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload))) // #nosec G115 -- checked <= maxLen
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(payload)
	return err
}

func readFramedJSON(r io.Reader, maxLen int, out interface{}) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(hdr[:])
	if size == 0 || int(size) > maxLen {
		return fmt.Errorf("p2p framed message length %d outside (0, %d]", size, maxLen)
	}
	// Read incrementally via LimitReader rather than preallocating up to 16 MiB on unverified headers.
	buf, err := io.ReadAll(io.LimitReader(r, int64(size)))
	if err != nil {
		return err
	}
	if len(buf) != int(size) {
		return io.ErrUnexpectedEOF
	}
	return json.Unmarshal(buf, out)
}

func (n *Node) handleSyncStream(s network.Stream) {
	defer func() { _ = s.Close() }()
	remote := s.Conn().RemotePeer()
	if n.rm != nil && (!n.rm.AllowSync(remote) || n.rm.IsBanned(remote)) {
		// Enforce sync rate-limiting strictly by dropping/resetting the excess stream
		// without issuing cumulative penalties that could permanently ban lagging honest peers.
		_ = s.Reset()
		return
	}
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	var req SyncReq
	if err := readFramedJSON(s, maxSyncStreamReqBytes, &req); err != nil {
		if n.rm != nil {
			n.rm.Penalize(remote, PenaltyInvalidTxFormat, "bad direct sync req")
		}
		return
	}
	if req.MaxCount == 0 || req.MaxCount > 128 {
		req.MaxCount = 128
	}

	n.syncMu.RLock()
	responder := n.syncResponder
	n.syncMu.RUnlock()

	var res SyncRes
	if responder != nil {
		res = responder(req)
	}
	_ = writeFramedJSON(s, maxSyncStreamRespBytes, res)
}

// RequestSync performs a rate-limited direct stream block fetch from one target peer,
// eliminating global GossipSub sync amplification.
func (n *Node) RequestSync(ctx context.Context, pid peer.ID, req SyncReq) (SyncRes, error) {
	if n.host == nil {
		return SyncRes{}, errors.New("p2p host not initialized")
	}
	if n.rm != nil && n.rm.IsBanned(pid) {
		return SyncRes{}, errors.New("target peer is banned")
	}
	sCtx, cancel := context.WithTimeout(ctx, streamIOTimeout)
	defer cancel()
	s, err := n.host.NewStream(sCtx, pid, SyncStreamProtocol)
	if err != nil {
		return SyncRes{}, err
	}
	defer func() { _ = s.Close() }()
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	if req.MaxCount == 0 || req.MaxCount > 128 {
		req.MaxCount = 128
	}
	if err := writeFramedJSON(s, maxSyncStreamReqBytes, req); err != nil {
		return SyncRes{}, err
	}
	var res SyncRes
	if err := readFramedJSON(s, maxSyncStreamRespBytes, &res); err != nil {
		return SyncRes{}, err
	}
	return res, nil
}

func (n *Node) handlePexStream(s network.Stream) {
	defer func() { _ = s.Close() }()
	remote := s.Conn().RemotePeer()
	if n.rm != nil && (!n.rm.AllowPex(remote) || n.rm.IsBanned(remote)) {
		_ = s.Reset()
		return
	}
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	n.syncMu.RLock()
	loopbackOnly := n.loopbackOnly
	n.syncMu.RUnlock()

	var addrs []string
	for _, pid := range n.host.Network().Peers() {
		if pid == remote || (n.rm != nil && n.rm.IsBanned(pid)) {
			continue
		}
		for _, a := range n.host.Peerstore().Addrs(pid) {
			ip, err := manet.ToIP(a)
			if err != nil || !pexAllowedIP(ip, loopbackOnly) {
				continue
			}
			addrs = append(addrs, fmt.Sprintf("%s/p2p/%s", a.String(), pid.String()))
			break
		}
		if len(addrs) >= 32 {
			break
		}
	}
	_ = writeFramedJSON(s, maxPexStreamBytes, addrs)
}

// ExchangePeers queries a connected peer for known multiaddresses (Peer Exchange beyond LAN mDNS).
func (n *Node) ExchangePeers(ctx context.Context, pid peer.ID) ([]string, error) {
	if n.host == nil {
		return nil, errors.New("p2p host not initialized")
	}
	sCtx, cancel := context.WithTimeout(ctx, streamIOTimeout)
	defer cancel()
	s, err := n.host.NewStream(sCtx, pid, PexStreamProtocol)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	_ = s.SetDeadline(time.Now().Add(streamIOTimeout))

	var addrs []string
	if err := readFramedJSON(s, maxPexStreamBytes, &addrs); err != nil {
		return nil, err
	}
	return addrs, nil
}

func (n *Node) pexLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	peerIdx := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			peers := n.host.Network().Peers()
			if len(peers) == 0 || len(peers) >= 16 {
				continue
			}
			target := peers[peerIdx%len(peers)]
			peerIdx++
			discovered, err := n.ExchangePeers(ctx, target)
			if err != nil {
				continue
			}
			n.syncMu.RLock()
			loopbackOnly := n.loopbackOnly
			n.syncMu.RUnlock()
			for _, addr := range discovered {
				if n.PeerCount() >= 20 {
					break
				}
				if !pexAllowedMultiaddr(addr, loopbackOnly) {
					continue
				}
				if info, err := peer.AddrInfoFromString(addr); err != nil || info.ID == n.host.ID() ||
					n.host.Network().Connectedness(info.ID) == network.Connected {
					continue
				}
				cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				_ = n.Connect(cCtx, addr)
				cancel()
			}
		}
	}
}
