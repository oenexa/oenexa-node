package rpc

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/oenexa/oenexa/internal/metrics"
	"github.com/oenexa/oenexa/internal/upgrade"
)

// handleRPC handles all inbound JSON-RPC requests (both single and batch).
func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	if origin := s.allowOriginHeader(r.Header.Get("Origin")); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With")

	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "method isn't allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
	if err != nil {
		writeJSON(w, errResponse(nil, CodeParseError, "read body: "+err.Error()))
		return
	}
	if len(body) > maxRequestBody {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		writeJSON(w, errResponse(nil, CodeInvalidRequest, "request body too large"))
		return
	}

	trimmed := strings.TrimSpace(string(body))
	if len(trimmed) == 0 {
		writeJSON(w, errResponse(nil, CodeInvalidRequest, "empty request body"))
		return
	}

	// Detect batch vs. single request.
	if trimmed[0] == '[' {
		s.handleBatch(w, r, body)
		return
	}
	s.handleSingle(w, r, body)
}

func (s *Server) handleSingle(w http.ResponseWriter, r *http.Request, body []byte) {
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, errResponse(nil, CodeParseError, err.Error()))
		return
	}
	if req.JSONRPC != "2.0" {
		writeJSON(w, errResponse(req.ID, CodeInvalidRequest, "jsonrpc must be \"2.0\""))
		return
	}
	if !s.authorizedAdminMethod(r, req.Method) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		writeJSON(w, errResponse(req.ID, CodeUnauthorized, "unauthorized admin RPC method"))
		return
	}
	metrics.RPCRequests.WithLabelValues(req.Method).Inc()
	resp := s.api.Dispatch(&req)
	if resp.Error != nil {
		metrics.RPCErrors.WithLabelValues(req.Method).Inc()
	}
	writeJSON(w, resp)
}

func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request, body []byte) {
	var reqs []json.RawMessage
	if err := json.Unmarshal(body, &reqs); err != nil {
		writeJSON(w, errResponse(nil, CodeParseError, err.Error()))
		return
	}
	if len(reqs) == 0 {
		writeJSON(w, errResponse(nil, CodeInvalidRequest, "empty batch"))
		return
	}
	if len(reqs) > maxBatchSize {
		writeJSON(w, errResponse(nil, CodeInvalidRequest, "batch exceeds maximum allowed size"))
		return
	}

	responses := make([]*Response, 0, len(reqs))
	for _, raw := range reqs {
		var req Request
		if err := json.Unmarshal(raw, &req); err != nil {
			responses = append(responses, errResponse(nil, CodeParseError, err.Error()))
			continue
		}
		if req.JSONRPC != "2.0" {
			responses = append(responses, errResponse(req.ID, CodeInvalidRequest, "jsonrpc must be \"2.0\""))
			continue
		}
		if !s.authorizedAdminMethod(r, req.Method) {
			responses = append(responses, errResponse(req.ID, CodeUnauthorized, "unauthorized admin RPC method"))
			continue
		}
		metrics.RPCRequests.WithLabelValues(req.Method).Inc()
		resp := s.api.Dispatch(&req)
		if resp.Error != nil {
			metrics.RPCErrors.WithLabelValues(req.Method).Inc()
		}
		responses = append(responses, resp)
	}
	writeJSON(w, responses)
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if origin := s.allowOriginHeader(r.Header.Get("Origin")); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	var height uint64
	var stateRoot string
	var peers int
	var pending int
	ver := upgrade.Current().String()

	if s.api != nil {
		if s.api.engine != nil {
			height = s.api.engine.Height()
			if height > 0 {
				if blk := s.api.engine.BlockByHeight(height - 1); blk != nil {
					stateRoot = "0x" + hex.EncodeToString(blk.Header.StateRoot[:])
				}
			}
		}
		if s.api.peersFn != nil {
			peers = s.api.peersFn()
		}
		if s.api.pool != nil {
			pending = s.api.pool.Len()
		}
		if s.api.version != "" {
			ver = s.api.version
		}
	}

	s.mu.Lock()
	netName := s.networkName
	s.mu.Unlock()
	if netName == "" {
		netName = "mainnet"
	}

	resp := map[string]interface{}{
		"version":      ver,
		"network":      netName,
		"chain_height": height,
		"peer_count":   peers,
		"pending_tx":   pending,
		"state_root":   stateRoot,
		"timestamp":    time.Now().UTC(),
		"online":       true,
	}

	_ = json.NewEncoder(w).Encode(resp)
}
