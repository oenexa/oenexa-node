package rpc

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const defaultWasmAssetDir = "/wasm"

var allowedWasmAssets = map[string]string{
	"onx-wallet.wasm": "application/wasm",
	"wasm_exec.js":    "application/javascript; charset=utf-8",
}

func resolveDefaultWasmDir() string {
	if envDir := strings.TrimSpace(os.Getenv("ONX_WASM_DIR")); envDir != "" {
		return envDir
	}
	return defaultWasmAssetDir
}

// SetWasmDir overrides the directory from which /wasm/* post-quantum wallet assets are served.
func (s *Server) SetWasmDir(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wasmDir = strings.TrimSpace(dir)
}

func (s *Server) getWasmDir() string {
	s.mu.Lock()
	dir := s.wasmDir
	s.mu.Unlock()
	if dir == "" {
		return resolveDefaultWasmDir()
	}
	return dir
}

func (s *Server) handleWasmAssets(w http.ResponseWriter, r *http.Request) {
	if origin := s.allowOriginHeader(r.Header.Get("Origin")); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	name := strings.TrimPrefix(r.URL.Path, "/wasm/")
	contentType, ok := allowedWasmAssets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}

	fullPath := filepath.Join(s.getWasmDir(), name)
	f, err := os.Open(fullPath) // #nosec G304 -- filename is strictly whitelisted in allowedWasmAssets
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=300, must-revalidate")
	http.ServeContent(w, r, name, stat.ModTime(), f)
}
