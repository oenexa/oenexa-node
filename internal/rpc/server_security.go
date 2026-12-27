package rpc

import (
	"crypto/subtle"
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"time"
)

var defaultAdminMethods = []string{
	"onxc_getQuantumSecurityReport",
	"onxc_getConsensusStatus",
}

// SetAuthToken configures optional HTTP Bearer token authentication on all non-probe RPC routes.
func (s *Server) SetAuthToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authToken = strings.TrimSpace(token)
}

// SetAdminAuth configures optional Bearer token authorization scoped specifically to admin RPC methods.
func (s *Server) SetAdminAuth(token string, methods []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adminToken = strings.TrimSpace(token)
	targetMethods := methods
	if len(targetMethods) == 0 {
		targetMethods = defaultAdminMethods
	}
	s.adminMethods = make(map[string]bool, len(targetMethods))
	for _, m := range targetMethods {
		trimmed := strings.TrimSpace(m)
		if trimmed != "" {
			s.adminMethods[trimmed] = true
		}
	}
}

// SetTLS configures native TLS certificates for HTTPS JSON-RPC / Rosetta serving.
func (s *Server) SetTLS(certFile, keyFile string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tlsCertFile = strings.TrimSpace(certFile)
	s.tlsKeyFile = strings.TrimSpace(keyFile)
	if s.tlsCertFile != "" && s.tlsKeyFile != "" {
		s.http.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	} else {
		s.http.TLSConfig = nil
	}
}

func isProbePath(path string) bool {
	return path == "/healthz" || path == "/livez" || path == "/readyz"
}

func checkBearerToken(r *http.Request, expected string) bool {
	if expected == "" {
		return true
	}
	if r == nil {
		return false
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

func (s *Server) authorized(r *http.Request) bool {
	s.mu.Lock()
	expected := s.authToken
	adminTok := s.adminToken
	s.mu.Unlock()
	if expected == "" {
		return true
	}
	if checkBearerToken(r, expected) {
		return true
	}
	// Allow admin Bearer credentials to pass general route auth so configuring
	// distinct auth_token and admin_token does not mutually lock out admin calls.
	return adminTok != "" && checkBearerToken(r, adminTok)
}

func (s *Server) authorizedAdminMethod(r *http.Request, method string) bool {
	s.mu.Lock()
	adminTok := s.adminToken
	protected := s.adminMethods[method]
	s.mu.Unlock()
	if adminTok == "" || !protected {
		return true
	}
	return checkBearerToken(r, adminTok)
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

func (s *Server) applyCORSHeaders(w http.ResponseWriter, r *http.Request, methods, headers string) {
	if origin := s.allowOriginHeader(r.Header.Get("Origin")); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	w.Header().Set("Access-Control-Allow-Methods", methods)
	w.Header().Set("Access-Control-Allow-Headers", headers)
}

const (
	maxRateLimitBuckets = 10_000
	rateLimitStaleAge   = 5 * time.Minute
)

func (s *Server) allowIP(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rateRPS <= 0 || s.rateBurst <= 0 {
		return true
	}
	now := time.Now()
	b, ok := s.buckets[ip]
	if !ok {
		if len(s.buckets) >= maxRateLimitBuckets {
			var oldestKey string
			var oldestSeen time.Time
			for k, entry := range s.buckets {
				if now.Sub(entry.lastSeen) > rateLimitStaleAge {
					delete(s.buckets, k)
					continue
				}
				if oldestKey == "" || entry.lastSeen.Before(oldestSeen) {
					oldestKey = k
					oldestSeen = entry.lastSeen
				}
			}
			// Enforce hard memory cap even under active IP-rotation floods.
			if len(s.buckets) >= maxRateLimitBuckets && oldestKey != "" {
				delete(s.buckets, oldestKey)
			}
		}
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
