package rpc_test

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRPC_ServesWhitelistedWasmWalletAssets(t *testing.T) {
	ts, srv := buildRealServer(t)

	wasmDir := t.TempDir()
	wasmPayload := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	execPayload := []byte("globalThis.Go = class Go {};")
	if err := os.WriteFile(filepath.Join(wasmDir, "onx-wallet.wasm"), wasmPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wasmDir, "wasm_exec.js"), execPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	srv.SetWasmDir(wasmDir)

	// 1. Serves onx-wallet.wasm with application/wasm content type
	resp, err := http.Get(ts.URL + "/wasm/onx-wallet.wasm")
	if err != nil {
		t.Fatalf("GET onx-wallet.wasm: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for onx-wallet.wasm, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/wasm" {
		t.Fatalf("expected Content-Type application/wasm, got %q", ct)
	}
	if !bytes.Equal(body, wasmPayload) {
		t.Fatalf("unexpected wasm payload: %x", body)
	}

	// 2. Serves wasm_exec.js with JavaScript content type
	respJS, err := http.Get(ts.URL + "/wasm/wasm_exec.js")
	if err != nil {
		t.Fatalf("GET wasm_exec.js: %v", err)
	}
	bodyJS, _ := io.ReadAll(respJS.Body)
	_ = respJS.Body.Close()
	if respJS.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for wasm_exec.js, got %d", respJS.StatusCode)
	}
	if ct := respJS.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("expected JavaScript Content-Type, got %q", ct)
	}
	if !bytes.Equal(bodyJS, execPayload) {
		t.Fatalf("unexpected wasm_exec.js payload: %q", string(bodyJS))
	}

	// 3. Rejects non-whitelisted files & path traversal attempts
	for _, p := range []string{"/wasm/secret.txt", "/wasm/../go.mod", "/wasm/"} {
		r, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d", p, r.StatusCode)
		}
	}

	// 4. Rejects POST method with 405
	rPost, err := http.Post(ts.URL+"/wasm/onx-wallet.wasm", "application/octet-stream", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("POST onx-wallet.wasm: %v", err)
	}
	_ = rPost.Body.Close()
	if rPost.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /wasm/onx-wallet.wasm, got %d", rPost.StatusCode)
	}

	// 5. Missing asset directory fails closed with 404
	srv.SetWasmDir(filepath.Join(wasmDir, "missing-subdir"))
	rMissing, err := http.Get(ts.URL + "/wasm/onx-wallet.wasm")
	if err != nil {
		t.Fatalf("GET missing wasm dir: %v", err)
	}
	_ = rMissing.Body.Close()
	if rMissing.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing wasm dir, got %d", rMissing.StatusCode)
	}
}
