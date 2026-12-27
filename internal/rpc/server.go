package rpc

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/oenexa/oenexa/internal/rosetta"
)

const (
	maxRequestBody = 4 << 20 // 4 MiB
	maxBatchSize   = 100
)

type ipBucket struct {
	tokens   float64
	lastSeen time.Time
}

// Server is the JSON-RPC 2.0 and Rosetta HTTP server.
type Server struct {
	api          *API
	rosetta      *rosetta.Handler
	http         *http.Server
	mu           sync.Mutex
	wg           sync.WaitGroup
	stopOnce     sync.Once
	stopCh       chan struct{}
	rateRPS      float64
	rateBurst    int
	buckets      map[string]*ipBucket
	corsOrigins  []string
	authToken    string
	adminToken   string
	adminMethods map[string]bool
	tlsCertFile  string
	tlsKeyFile   string
	readyFn      func() bool
	networkName  string
	wasmDir      string
	streamMu       sync.RWMutex
	streamSeq      uint64
	streamSubs     map[uint64]chan *BlockInfo
	streamSubIPs   map[uint64]string
	streamIPCounts map[string]int
}

// NewServer creates a JSON-RPC HTTP server that listens on addr.
// readTimeout and writeTimeout default to 30 s if zero.
func NewServer(addr string, api *API, readTimeout, writeTimeout time.Duration) *Server {
	if readTimeout <= 0 {
		readTimeout = 30 * time.Second
	}
	if writeTimeout <= 0 {
		writeTimeout = 30 * time.Second
	}

	mux := http.NewServeMux()
	s := &Server{
		api:         api,
		stopCh:      make(chan struct{}),
		rateRPS:     100,
		rateBurst:   250,
		buckets:     make(map[string]*ipBucket),
		networkName: "mainnet",
		wasmDir:        resolveDefaultWasmDir(),
		streamSubs:     make(map[uint64]chan *BlockInfo),
		streamSubIPs:   make(map[uint64]string),
		streamIPCounts: make(map[string]int),
	}
	mux.HandleFunc("/", s.handleRPC)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("alive"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.mu.Lock()
		fn := s.readyFn
		s.mu.Unlock()
		if fn != nil && !fn() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready"))
	})
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/events", s.handleEventsSSE)
	mux.HandleFunc("/ws", s.handleWebSocket)
	mux.HandleFunc("/wasm/", s.handleWasmAssets)

	// Mount Coinbase Rosetta v1.4.14 Data & Construction API endpoints
	if api != nil {
		rosettaHandler := rosetta.NewHandler(api.engine, api.st, api.pool, api.peersFn, api.broadcastTxFn)
		rosettaHandler.SetChainID(api.effectiveChainID())
		if api.version != "" {
			rosettaHandler.SetNodeVersion(api.version)
		}
		if api.blockStore != nil {
			rosettaHandler.SetBlockStore(api.blockStore)
		}
		if api.peerIDsFn != nil {
			rosettaHandler.SetPeerIDsFn(api.peerIDsFn)
		}
		rosettaHandler.RegisterRoutes(mux)
		s.rosetta = rosettaHandler
	}

	s.http = &http.Server{
		Addr:              addr,
		Handler:           s.withSecurityAndRateLimit(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	return s
}

// SetReadinessFn sets the health check predicate for /readyz.
func (s *Server) SetReadinessFn(fn func() bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readyFn = fn
}

// SetNetworkName configures the network name reported on /api/status and Rosetta /network/list.
func (s *Server) SetNetworkName(name string) {
	s.mu.Lock()
	s.networkName = name
	r := s.rosetta
	s.mu.Unlock()
	if r != nil && name != "" {
		r.SetNetwork(name)
	}
}

// ServeHTTP implements http.Handler so the Server can be used directly in tests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.http.Handler.ServeHTTP(w, r)
}

func (s *Server) closeStop() {
	if s.stopCh != nil {
		s.stopOnce.Do(func() {
			close(s.stopCh)
		})
	}
}

// Start begins serving requests in a background goroutine.
// It shuts down gracefully when ctx is canceled or Shutdown is called.
func (s *Server) Start(ctx context.Context) {
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		select {
		case <-ctx.Done():
			shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = s.http.Shutdown(shutCtx)
		case <-s.stopCh:
		}
	}()
	go func() {
		defer s.wg.Done()
		defer s.closeStop()
		s.mu.Lock()
		certFile := s.tlsCertFile
		keyFile := s.tlsKeyFile
		s.mu.Unlock()
		if certFile != "" && keyFile != "" {
			log.Printf("[rpc] JSON-RPC server listening on https://%s", s.http.Addr)
			if err := s.http.ListenAndServeTLS(certFile, keyFile); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("[rpc] TLS listen error: %v", err)
			}
			return
		}
		log.Printf("[rpc] JSON-RPC server listening on http://%s", s.http.Addr)
		if err := s.http.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[rpc] HTTP listen error: %v", err)
		}
	}()
}

// Shutdown gracefully stops the RPC server and waits for active handlers to drain.
func (s *Server) Shutdown(ctx context.Context) error {
	s.closeStop()
	err := s.http.Shutdown(ctx)
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
