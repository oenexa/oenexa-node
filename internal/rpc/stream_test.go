package rpc_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/rpc"
	"github.com/oenexa/oenexa/internal/state"
)

func buildStreamTestServer(t *testing.T) (*httptest.Server, *rpc.Server, *crypto.Wallet) {
	t.Helper()
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address})
	genesis := genCfg.Build()
	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	pool := mempool.New(0)
	validator := &consensus.Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1}
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{validator})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	engine := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, genesis, nil, nil)
	api := rpc.NewAPI(engine, st, pool, nil, nil, "test")
	srv := rpc.NewServer("127.0.0.1:0", api, 5*time.Second, 5*time.Second)
	ts := httptest.NewServer(srv)
	t.Cleanup(func() {
		_ = srv.Shutdown(context.Background())
		ts.Close()
	})
	return ts, srv, w
}

func makeSampleBlock(height uint64, val [crypto.AddressSize]byte) *core.Block {
	blk := &core.Block{
		Header: core.BlockHeader{
			Height:        height,
			Timestamp:     time.Now().UnixNano(),
			ValidatorAddr: val,
			BaseFee:       core.InitialBaseFee,
			GasLimit:      core.BlockGasLimit,
		},
	}
	blk.Hash = blk.ComputeHash()
	return blk
}

func TestRPC_SSEStreamReceivesInitialAndPublishedBlocks(t *testing.T) {
	ts, srv, w := buildStreamTestServer(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("unexpected Content-Type %q", ct)
	}

	scanner := bufio.NewScanner(resp.Body)
	readSSEBlock := func() rpc.BlockInfo {
		t.Helper()
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var info rpc.BlockInfo
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &info); err != nil {
					t.Fatalf("unmarshal SSE block: %v", err)
				}
				return info
			}
		}
		t.Fatalf("SSE stream ended before receiving block event (err=%v)", scanner.Err())
		return rpc.BlockInfo{}
	}

	first := readSSEBlock()
	if first.Height != 0 {
		t.Fatalf("expected initial genesis height 0, got %d", first.Height)
	}

	srv.PublishBlock(makeSampleBlock(1, w.Address))
	second := readSSEBlock()
	if second.Height != 1 {
		t.Fatalf("expected streamed block height 1, got %d", second.Height)
	}
}

func TestRPC_WebSocketNewHeadsAndETHSubscribeFlow(t *testing.T) {
	ts, srv, w := buildStreamTestServer(t)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"

	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("Dial /ws: %v", err)
	}
	_ = resp.Body.Close()
	defer func() { _ = conn.Close() }()

	var initial struct {
		Type  string        `json:"type"`
		Block rpc.BlockInfo `json:"block"`
	}
	if err := conn.ReadJSON(&initial); err != nil {
		t.Fatalf("ReadJSON initial frame: %v", err)
	}
	if initial.Type != "newHead" || initial.Block.Height != 0 {
		t.Fatalf("unexpected initial WS frame: %+v", initial)
	}

	subReq := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      42,
		"method":  "eth_subscribe",
		"params":  []string{"newHeads"},
	}
	if err := conn.WriteJSON(subReq); err != nil {
		t.Fatalf("WriteJSON subscribe: %v", err)
	}

	var subAck struct {
		Result string `json:"result"`
	}
	if err := conn.ReadJSON(&subAck); err != nil {
		t.Fatalf("ReadJSON subscribe ack: %v", err)
	}
	if subAck.Result != "0xonxheads" {
		t.Fatalf("unexpected subscription id %q", subAck.Result)
	}

	srv.PublishBlock(makeSampleBlock(7, w.Address))

	var note struct {
		Method string `json:"method"`
		Params struct {
			Subscription string        `json:"subscription"`
			Result       rpc.BlockInfo `json:"result"`
		} `json:"params"`
	}
	if err := conn.ReadJSON(&note); err != nil {
		t.Fatalf("ReadJSON subscription notification: %v", err)
	}
	if note.Method != "eth_subscription" || note.Params.Result.Height != 7 {
		t.Fatalf("unexpected eth_subscription payload: %+v", note)
	}
}

func TestRPC_StreamSecurityOriginAndBearerAuth(t *testing.T) {
	ts, srv, _ := buildStreamTestServer(t)
	srv.SetCORSAllowedOrigins([]string{"https://oenexa.com", "https://www.oenexa.com"})
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"

	hdr := http.Header{}
	hdr.Set("Origin", "https://evil.example")
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if conn != nil {
		_ = conn.Close()
	}
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 cross-origin WS rejection, got err=%v resp=%v", err, resp)
	}

	srv.SetAuthToken("secret-stream-token")
	respUnauth, err := http.Get(ts.URL + "/api/events")
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	_ = respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when auth_token is set, got %d", respUnauth.StatusCode)
	}
}
