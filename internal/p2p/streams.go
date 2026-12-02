package p2p

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	manet "github.com/multiformats/go-multiaddr/net"
)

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
		if n.rm != nil {
			n.rm.Penalize(remote, PenaltySpam, "sync stream rate limit")
		}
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

	var addrs []string
	for _, pid := range n.host.Network().Peers() {
		if pid == remote || (n.rm != nil && n.rm.IsBanned(pid)) {
			continue
		}
		for _, a := range n.host.Peerstore().Addrs(pid) {
			ip, err := manet.ToIP(a)
			if err != nil || ip == nil || ip.IsUnspecified() {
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
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			peers := n.host.Network().Peers()
			if len(peers) == 0 || len(peers) >= 16 {
				continue
			}
			discovered, err := n.ExchangePeers(ctx, peers[0])
			if err != nil {
				continue
			}
			for _, addr := range discovered {
				if n.PeerCount() >= 20 {
					break
				}
				cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				_ = n.Connect(cCtx, addr)
				cancel()
			}
		}
	}
}
