package rpc

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/oenexa/oenexa/internal/core"
)

const (
	maxStreamSubscribers      = 128
	maxStreamSubscribersPerIP = 16
	streamSubscriberBuffer    = 32
	streamHeartbeatInterval = 15 * time.Second
	wsReadLimit             = 64 << 10
	wsPongWait              = 60 * time.Second
	wsPingInterval          = 25 * time.Second
	wsWriteTimeout          = 10 * time.Second
	wsNewHeadsSubID         = "0xonxheads"
)

type wsBlockFrame struct {
	Type  string     `json:"type"`
	Block *BlockInfo `json:"block"`
}

type wsSubParams struct {
	Subscription string     `json:"subscription"`
	Result       *BlockInfo `json:"result"`
}

type wsSubNotification struct {
	JSONRPC string      `json:"jsonrpc"`
	Method  string      `json:"method"`
	Params  wsSubParams `json:"params"`
}

func (s *Server) subscribeBlocks(remoteIP string) (uint64, chan *BlockInfo, error) {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if len(s.streamSubs) >= maxStreamSubscribers {
		return 0, nil, errors.New("stream subscriber limit reached")
	}
	if remoteIP != "" && s.streamIPCounts[remoteIP] >= maxStreamSubscribersPerIP {
		return 0, nil, errors.New("per-IP stream subscriber limit reached")
	}
	if s.streamSubs == nil {
		s.streamSubs = make(map[uint64]chan *BlockInfo)
	}
	if s.streamSubIPs == nil {
		s.streamSubIPs = make(map[uint64]string)
	}
	if s.streamIPCounts == nil {
		s.streamIPCounts = make(map[string]int)
	}
	s.streamSeq++
	id := s.streamSeq
	ch := make(chan *BlockInfo, streamSubscriberBuffer)
	s.streamSubs[id] = ch
	if remoteIP != "" {
		s.streamSubIPs[id] = remoteIP
		s.streamIPCounts[remoteIP]++
	}
	return id, ch, nil
}

func (s *Server) unsubscribeBlocks(id uint64) {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	delete(s.streamSubs, id)
	if ip, ok := s.streamSubIPs[id]; ok {
		delete(s.streamSubIPs, id)
		if s.streamIPCounts[ip] <= 1 {
			delete(s.streamIPCounts, ip)
		} else {
			s.streamIPCounts[ip]--
		}
	}
}

// PublishBlock broadcasts a newly committed or synced block to active WebSocket and SSE subscribers.
// Non-blocking: slow consumers drop events rather than delaying consensus commits.
func (s *Server) PublishBlock(blk *core.Block) {
	if s == nil || blk == nil {
		return
	}
	info := blockToInfo(blk)
	s.streamMu.RLock()
	defer s.streamMu.RUnlock()
	for _, ch := range s.streamSubs {
		select {
		case ch <- info:
		default:
		}
	}
}

func (s *Server) latestTipBlock() *BlockInfo {
	if s == nil || s.api == nil || s.api.engine == nil {
		return nil
	}
	h := s.api.engine.Height()
	if h == 0 {
		return nil
	}
	blk := s.api.engine.BlockByHeight(h - 1)
	if blk == nil {
		return nil
	}
	return blockToInfo(blk)
}

func (s *Server) checkWSOrigin(r *http.Request) bool {
	if r == nil {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if s.allowOriginHeader(origin) != "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return r.Host != "" && strings.EqualFold(u.Host, r.Host)
}

func writeSSEBlock(w http.ResponseWriter, flusher http.Flusher, info *BlockInfo) error {
	payload, err := json.Marshal(info)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: block\ndata: %s\n\n", payload); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

// handleEventsSSE streams committed blocks over Server-Sent Events (GET /api/events).
func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	s.applyCORSHeaders(w, r, "GET, OPTIONS", "Content-Type, Authorization")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	id, ch, err := s.subscribeBlocks(clientIP(r.RemoteAddr))
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer s.unsubscribeBlocks(id)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	if tip := s.latestTipBlock(); tip != nil {
		if err := writeSSEBlock(w, flusher, tip); err != nil {
			return
		}
	}

	heartbeat := time.NewTicker(streamHeartbeatInterval)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.stopCh:
			return
		case blk := <-ch:
			if blk == nil {
				continue
			}
			if err := writeSSEBlock(w, flusher, blk); err != nil {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleWSClientMessage(raw []byte, subCh chan<- bool, ackCh chan<- interface{}) {
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil || req.Method == "" {
		return
	}
	switch req.Method {
	case "eth_subscribe", "onxc_subscribe":
		var params []string
		if err := json.Unmarshal(req.Params, &params); err == nil && len(params) > 0 && params[0] != "newHeads" {
			sendWSControl(ackCh, errResponse(req.ID, CodeInvalidParams, "only newHeads subscription is supported"))
			return
		}
		select {
		case subCh <- true:
		default:
		}
		sendWSControl(ackCh, okResponse(req.ID, wsNewHeadsSubID))
	case "eth_unsubscribe", "onxc_unsubscribe":
		select {
		case subCh <- false:
		default:
		}
		sendWSControl(ackCh, okResponse(req.ID, true))
	}
}

func sendWSControl(ackCh chan<- interface{}, msg interface{}) {
	select {
	case ackCh <- msg:
	default:
	}
}

func writeWSJSON(conn *websocket.Conn, v interface{}) error {
	if err := conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout)); err != nil {
		return err
	}
	return conn.WriteJSON(v)
}

func emitWSBlock(conn *websocket.Conn, rpcSubActive bool, blk *BlockInfo) error {
	if rpcSubActive {
		note := wsSubNotification{
			JSONRPC: "2.0",
			Method:  "eth_subscription",
			Params: wsSubParams{
				Subscription: wsNewHeadsSubID,
				Result:       blk,
			},
		}
		return writeWSJSON(conn, note)
	}
	return writeWSJSON(conn, wsBlockFrame{Type: "newHead", Block: blk})
}

// handleWebSocket streams real-time block commitments over RFC 6455 WebSocket (GET /ws).
func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id, ch, err := s.subscribeBlocks(clientIP(r.RemoteAddr))
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer s.unsubscribeBlocks(id)

	upgrader := websocket.Upgrader{
		ReadBufferSize:   4096,
		WriteBufferSize:  4096,
		HandshakeTimeout: 5 * time.Second,
		CheckOrigin:      s.checkWSOrigin,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	conn.SetReadLimit(wsReadLimit)
	_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsPongWait))
	})

	readDone := make(chan struct{})
	subCh := make(chan bool, 4)
	ackCh := make(chan interface{}, 8)

	go func() {
		defer close(readDone)
		for {
			_, msg, rErr := conn.ReadMessage()
			if rErr != nil {
				return
			}
			s.handleWSClientMessage(msg, subCh, ackCh)
		}
	}()

	defer func() {
		_ = conn.Close()
		<-readDone
	}()

	rpcSubActive := false
	if tip := s.latestTipBlock(); tip != nil {
		if err := emitWSBlock(conn, false, tip); err != nil {
			return
		}
	}

	pingTicker := time.NewTicker(wsPingInterval)
	defer pingTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.stopCh:
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseGoingAway, "server shutdown"),
				time.Now().Add(time.Second))
			return
		case <-readDone:
			return
		case active := <-subCh:
			rpcSubActive = active
		case ack := <-ackCh:
			if err := writeWSJSON(conn, ack); err != nil {
				return
			}
		case blk := <-ch:
			if blk == nil {
				continue
			}
			if err := emitWSBlock(conn, rpcSubActive, blk); err != nil {
				return
			}
		case <-pingTicker.C:
			if err := conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout)); err != nil {
				return
			}
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
