package rpc

import (
	"net/http"
	"os"
	"strings"
)

const defaultWasmAssetDir = "/wasm"

type wasmAssetSpec struct {
	filename    string
	contentType string
}

var allowedWasmAssets = map[string]wasmAssetSpec{
	"onx-wallet.wasm": {filename: "onx-wallet.wasm", contentType: "application/wasm"},
	"wasm_exec.js":    {filename: "wasm_exec.js", contentType: "application/javascript; charset=utf-8"},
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
	s.applyCORSHeaders(w, r, "GET, HEAD, OPTIONS", "Content-Type")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	name := strings.TrimPrefix(r.URL.Path, "/wasm/")
	asset, ok := allowedWasmAssets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}

	root, err := os.OpenRoot(s.getWasmDir())
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(asset.filename)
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

	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("Cache-Control", "public, max-age=300, must-revalidate")
	http.ServeContent(w, r, asset.filename, stat.ModTime(), f)
}
