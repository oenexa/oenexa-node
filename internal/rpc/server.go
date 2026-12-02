package rpc

import (
	"context"
	"crypto/subtle"
	"log"
	"net"
	"net/http"
	"strings"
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
	api         *API
	rosetta     *rosetta.Handler
	http        *http.Server
	mu          sync.Mutex
	wg          sync.WaitGroup
	stopOnce    sync.Once
	stopCh      chan struct{}
	rateRPS     float64
	rateBurst   int
	buckets     map[string]*ipBucket
	corsOrigins []string
	authToken   string
	readyFn     func() bool
	networkName string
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
	}
	mux.HandleFunc("/", s.handleRPC)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("alive"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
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

	// Mount Coinbase Rosetta v1.4.14 Data & Construction API endpoints
	if api != nil {
		rosettaHandler := rosetta.NewHandler(api.engine, api.st, api.pool, api.peersFn, api.broadcastTxFn)
		if api.blockStore != nil {
			rosettaHandler.SetBlockStore(api.blockStore)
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

// SetAuthToken configures optional HTTP Bearer token authentication on all non-probe RPC routes.
func (s *Server) SetAuthToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authToken = strings.TrimSpace(token)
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

func isProbePath(path string) bool {
	return path == "/healthz" || path == "/livez" || path == "/readyz"
}

func (s *Server) authorized(r *http.Request) bool {
	s.mu.Lock()
	expected := s.authToken
	s.mu.Unlock()
	if expected == "" {
		return true
	}
	if r.Method == http.MethodOptions {
		return true
	}
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, prefix) {
		return false
	}
	provided := strings.TrimPrefix(auth, prefix)
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func (s *Server) withSecurityAndRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !isProbePath(r.URL.Path) {
			if !s.authorized(r) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if !s.allowIP(clientIP(r.RemoteAddr)) {
				http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// SetRateLimit configures per-IP token-bucket rate limiting.
// Setting rps <= 0 or burst <= 0 disables rate limiting.
func (s *Server) SetRateLimit(rps float64, burst int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rateRPS = rps
	s.rateBurst = burst
	s.buckets = make(map[string]*ipBucket)
}

// SetCORSAllowedOrigins configures allowed CORS origins (empty defaults to "*" only when unauthenticated).
func (s *Server) SetCORSAllowedOrigins(origins []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.corsOrigins = append([]string(nil), origins...)
}

func (s *Server) allowOriginHeader(origin string) string {
	s.mu.Lock()
	origins := s.corsOrigins
	authEnabled := s.authToken != ""
	s.mu.Unlock()
	if len(origins) == 0 {
		if authEnabled {
			return ""
		}
		return "*"
	}
	for _, allowed := range origins {
		if allowed == "*" {
			return "*"
		}
		if origin != "" && allowed == origin {
			return origin
		}
	}
	return ""
}

func (s *Server) allowIP(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rateRPS <= 0 || s.rateBurst <= 0 {
		return true
	}
	now := time.Now()
	if len(s.buckets) > 10_000 {
		for k, b := range s.buckets {
			if now.Sub(b.lastSeen) > 5*time.Minute {
				delete(s.buckets, k)
			}
		}
	}
	b, ok := s.buckets[ip]
	if !ok {
		b = &ipBucket{tokens: float64(s.rateBurst), lastSeen: now}
		s.buckets[ip] = b
	} else {
		elapsed := now.Sub(b.lastSeen).Seconds()
		b.tokens += elapsed * s.rateRPS
		if maxTokens := float64(s.rateBurst); b.tokens > maxTokens {
			b.tokens = maxTokens
		}
		b.lastSeen = now
	}
	if b.tokens < 1.0 {
		return false
	}
	b.tokens -= 1.0
	return true
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil && host != "" {
		return host
	}
	return remoteAddr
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
		log.Printf("[rpc] JSON-RPC server listening on http://%s", s.http.Addr)
		_ = s.http.ListenAndServe()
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
