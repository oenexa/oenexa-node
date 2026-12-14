package rpc

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

func buildPhase5TestServer() *Server {
	w, _ := crypto.NewWallet()
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address})
	genesis := genCfg.Build()
	st := state.NewStateDB()
	pool := mempool.New(0)
	vs, _ := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1},
	})
	eng := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, genesis, nil, nil)
	return NewServer("127.0.0.1:0", NewAPI(eng, st, pool, nil, nil, "test"), 5*time.Second, 5*time.Second)
}

func TestPhase5_AdminScopeIsolationAndBatchRejection(t *testing.T) {
	srv := buildPhase5TestServer()
	srv.SetAdminAuth("super-admin-token", nil)

	// 1. Public method allowed without admin token.
	pubReq := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}`))
	pubRR := httptest.NewRecorder()
	srv.ServeHTTP(pubRR, pubReq)
	if pubRR.Code != http.StatusOK {
		t.Fatalf("public RPC status: want 200, got %d (%s)", pubRR.Code, pubRR.Body.String())
	}

	// 2. Protected admin method without token rejected with 401 and CodeUnauthorized.
	admUnauth := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"onxc_getQuantumSecurityReport","params":[]}`))
	admRR := httptest.NewRecorder()
	srv.ServeHTTP(admRR, admUnauth)
	if admRR.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin RPC status: want 401, got %d", admRR.Code)
	}
	var errRespObj Response
	if err := json.Unmarshal(admRR.Body.Bytes(), &errRespObj); err != nil || errRespObj.Error == nil || errRespObj.Error.Code != CodeUnauthorized {
		t.Fatalf("expected CodeUnauthorized (%d), got %+v (err=%v)", CodeUnauthorized, errRespObj, err)
	}

	// 3. Admin method with valid admin Bearer token succeeds.
	admAuth := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"jsonrpc":"2.0","id":3,"method":"onxc_getQuantumSecurityReport","params":[]}`))
	admAuth.Header.Set("Authorization", "Bearer super-admin-token")
	admOK := httptest.NewRecorder()
	srv.ServeHTTP(admOK, admAuth)
	if admOK.Code != http.StatusOK {
		t.Fatalf("authenticated admin RPC status: want 200, got %d (%s)", admOK.Code, admOK.Body.String())
	}

	// 4. Batch containing mixed public + admin call blocks only the admin item when unauthenticated.
	batchBody := `[{"jsonrpc":"2.0","id":10,"method":"eth_blockNumber","params":[]},{"jsonrpc":"2.0","id":11,"method":"onxc_getConsensusStatus","params":[]}]`
	batchReq := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(batchBody))
	batchRR := httptest.NewRecorder()
	srv.ServeHTTP(batchRR, batchReq)
	var batchResps []Response
	if err := json.Unmarshal(batchRR.Body.Bytes(), &batchResps); err != nil || len(batchResps) != 2 {
		t.Fatalf("decode batch responses: %v (%s)", err, batchRR.Body.String())
	}
	if batchResps[0].Error != nil {
		t.Fatalf("expected public batch item to succeed, got %+v", batchResps[0].Error)
	}
	if batchResps[1].Error == nil || batchResps[1].Error.Code != CodeUnauthorized {
		t.Fatalf("expected admin batch item CodeUnauthorized, got %+v", batchResps[1].Error)
	}
}

func TestPhase5_NativeTLSServerStart(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	derBytes, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	certFile := filepath.Join(dir, "rpc.crt")
	keyFile := filepath.Join(dir, "rpc.key")
	_ = os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes}), 0o600)
	_ = os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}), 0o600)

	// Pick free port on localhost.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	srv := buildPhase5TestServer()
	srv.http.Addr = addr
	srv.SetTLS(certFile, keyFile)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.Start(ctx)
	defer func() {
		shutCtx, scCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer scCancel()
		_ = srv.Shutdown(shutCtx)
	}()

	pool := x509.NewCertPool()
	cert, _ := x509.ParseCertificate(derBytes)
	pool.AddCert(cert)
	client := &http.Client{
		Timeout:   2 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}},
	}

	var resp *http.Response
	for i := 0; i < 15; i++ {
		resp, err = client.Get("https://" + addr + "/healthz")
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("HTTPS /healthz failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on TLS /healthz, got %d", resp.StatusCode)
	}
}
