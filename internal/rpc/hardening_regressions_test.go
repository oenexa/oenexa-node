package rpc

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

func setupHardeningRPC(t *testing.T) (*Server, *API, [crypto.AddressSize]byte, []byte, []byte, *mempool.Mempool) {
	t.Helper()
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}
	addr, pub, priv := w.Address, w.PublicKey, w.PrivateKey
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{addr})
	genCfg.Timestamp = time.Now().Add(-30 * time.Second).UnixNano()
	genesis := genCfg.Build()

	st := state.NewStateDB()
	for a, bal := range genCfg.Allocations {
		st.Credit(a, bal)
	}
	st.CommitRoot()
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: addr, PublicKey: pub, VotingPower: 100},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	pool := mempool.New(100)
	eng := consensus.NewEngine(addr, pub, priv, vs, st, pool, genesis, nil, nil)
	api := NewAPI(eng, st, pool, nil, func() int { return 0 }, "v1.0.0")
	srv := NewServer("127.0.0.1:0", api, 5*time.Second, 5*time.Second)
	return srv, api, addr, pub, priv, pool
}

func callRPCWithAuth(t *testing.T, srv *Server, bearer, method string, params interface{}) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		t.Fatalf("marshal rpc: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func TestRPC_AuthAndAdminTokenCoexistenceAndProbeMethods(t *testing.T) {
	srv, _, _, _, _, _ := setupHardeningRPC(t)
	srv.SetAuthToken("user-token")
	srv.SetAdminAuth("admin-token", nil)

	// Unauthenticated request rejected.
	rec := callRPCWithAuth(t, srv, "", "onxc_chainInfo", []interface{}{})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Regular user token works on public methods, rejected on admin method.
	rec = callRPCWithAuth(t, srv, "user-token", "onxc_chainInfo", []interface{}{})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for user-token on onxc_chainInfo, got %d", rec.Code)
	}
	rec = callRPCWithAuth(t, srv, "user-token", "onxc_getQuantumSecurityReport", []interface{}{})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for user-token on admin method, got %d", rec.Code)
	}

	// Admin token must NOT be locked out by distinct auth_token!
	rec = callRPCWithAuth(t, srv, "admin-token", "onxc_getQuantumSecurityReport", []interface{}{})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin-token on admin method, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Health probes accept GET and reject POST.
	for _, path := range []string{"/healthz", "/livez", "/readyz"} {
		getRec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, path, nil))
		if getRec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, getRec.Code)
		}
		postRec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, path, nil))
		if postRec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s = %d, want 405", path, postRec.Code)
		}
	}
}

func TestRPC_SupplyAccuracyNullResultMetricCardinalityAndCanonicalTx(t *testing.T) {
	srv, api, addr, pub, priv, pool := setupHardeningRPC(t)

	// 1. MetricMethodLabel must bucket arbitrary unknown methods into "unknown".
	if lbl := api.MetricMethodLabel("onxc_chainInfo"); lbl != "onxc_chainInfo" {
		t.Fatalf("known method label = %q", lbl)
	}
	if lbl := api.MetricMethodLabel("attacker_random_card_987654321"); lbl != "unknown" {
		t.Fatalf("unknown method label = %q, want unknown", lbl)
	}

	// 2. JSON-RPC 2.0 explicit "result":null when tx/receipt not found.
	missingHash := "0x" + strings.Repeat("aa", 32)
	rec := callRPCWithAuth(t, srv, "", "onxc_getTransactionByHash", []string{missingHash})
	if !strings.Contains(rec.Body.String(), `"result":null`) {
		t.Fatalf("expected explicit \"result\":null on missing tx, got: %s", rec.Body.String())
	}
	rec = callRPCWithAuth(t, srv, "", "onxc_getTransactionReceipt", []string{missingHash})
	if !strings.Contains(rec.Body.String(), `"result":null`) {
		t.Fatalf("expected explicit \"result\":null on missing receipt, got: %s", rec.Body.String())
	}

	// 3. Exact committed-tip supply accounting at genesis (height=1 => tip=0 => 10,000,000 ONXC, NOT 10,000,045).
	rec = callRPCWithAuth(t, srv, "", "onxc_getCirculatingSupply", []interface{}{})
	var resp struct {
		Result map[string]interface{} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal supply: %v", err)
	}
	wantNano := strconv.FormatUint(core.GenesisPremine, 10)
	if got := resp.Result["circulating_supply_nano_str"]; got != wantNano {
		t.Fatalf("genesis circulating_supply_nano_str = %v, want %s (no +45 ONXC off-by-one)", got, wantNano)
	}

	// 4. Reject fractional float block height in onxc_blockByHeight.
	rec = callRPCWithAuth(t, srv, "", "onxc_blockByHeight", []interface{}{1.5})
	if !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("expected fractional float block height rejection, got: %s", rec.Body.String())
	}

	// 5. Submit canonical ONXTX01 binary transaction via onxc_sendRawTransaction.
	var to [crypto.AddressSize]byte
	to[0] = 0x77
	tx := core.NewTransfer(addr, to, pub, 0, core.OneONXC, core.InitialBaseFee)
	if err := tx.Sign(priv); err != nil {
		t.Fatalf("Sign: %v", err)
	}
	rawBin, err := tx.EncodeCanonicalBinary()
	if err != nil {
		t.Fatalf("EncodeCanonicalBinary: %v", err)
	}
	rec = callRPCWithAuth(t, srv, "", "onxc_sendRawTransaction", []string{"0x" + hex.EncodeToString(rawBin)})
	if strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("onxc_sendRawTransaction(ONXTX01) failed: %s", rec.Body.String())
	}
	if pool.Len() != 1 {
		t.Fatalf("expected 1 tx in mempool after ONXTX01 broadcast, got %d", pool.Len())
	}
}
