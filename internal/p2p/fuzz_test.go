package p2p

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
)

// FuzzP2PPacketDecode ensures malformed length-prefixed P2P stream frames and
// gossip JSON packets never cause panics or oversized pre-allocations.
func FuzzP2PPacketDecode(f *testing.F) {
	var buf bytes.Buffer
	_ = writeFramedJSON(&buf, maxSyncStreamReqBytes, SyncReq{FromHeight: 1, MaxCount: 32})
	f.Add(buf.Bytes())

	buf.Reset()
	_ = writeFramedJSON(&buf, maxSyncStreamRespBytes, SyncRes{Blocks: []*core.Block{}})
	f.Add(buf.Bytes())

	// Claim a huge length prefix followed by short EOF.
	f.Add([]byte{0x01, 0x00, 0x00, 0x00, '{', '}'})
	f.Add([]byte{0x00, 0x00, 0x00, 0x00})
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		var req SyncReq
		_ = readFramedJSON(bytes.NewReader(data), maxSyncStreamReqBytes, &req)

		var res SyncRes
		_ = readFramedJSON(bytes.NewReader(data), maxSyncStreamRespBytes, &res)

		var peers []PeerInfo
		_ = readFramedJSON(bytes.NewReader(data), maxPexStreamBytes, &peers)

		_ = json.Unmarshal(data, &req)
		_ = json.Unmarshal(data, &res)
	})
}
