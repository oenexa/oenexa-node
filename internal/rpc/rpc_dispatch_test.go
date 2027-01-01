package rpc_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/rpc"
)

func TestRPC_BlockByHash(t *testing.T) {
	ts, _ := buildTestHandler(t) // we can use the handler from rpc_test.go
	// bad param
	resp := rpcCallErr(t, ts, "onxc_blockByHash", []string{"nothex"})
	if resp == nil {
		t.Errorf("expected error")
	}

	// good param but not found
	hash := crypto.Hash256([]byte("dummy"))
	_ = rpcCallErr(t, ts, "onxc_blockByHash", []string{crypto.ToHex(hash)})
}

func TestRPC_MissingParams(t *testing.T) {
	ts, _ := buildTestHandler(t)
	methods := []string{
		"onxc_blockByHeight",
		"onxc_blockByHash",
		"onxc_getBalance",
		"onxc_getTransactionCount",
		"onxc_sendRawTransaction",
	}
	for _, m := range methods {
		if err := rpcCallErr(t, ts, m, nil); err == nil {
			t.Errorf("expected error for missing params in %s", m)
		}
	}
}

func TestRPC_BlockByHeight_BadParams(t *testing.T) {
	ts, _ := buildTestHandler(t)
	resp := rpcCallErr(t, ts, "onxc_blockByHeight", []string{"notanumber"})
	if resp == nil {
		t.Errorf("expected error")
	}
	// Test out of bounds
	resp2 := rpcCallErr(t, ts, "onxc_blockByHeight", []uint64{9999})
	if resp2 == nil {
		t.Errorf("expected error for not found")
	}
}

func TestRPC_SendRawTransaction_Success(t *testing.T) {
	ts, w := buildTestHandler(t)
	tx := core.NewTransfer(w.Address, w.Address, w.PublicKey, 1, 100, core.InitialBaseFee)
	if err := tx.Sign(w.PrivateKey); err != nil {
		t.Fatal(err)
	}
	raw, _ := rpc.GobEncodeTx(tx)

	resp := rpcCallErr(t, ts, "onxc_sendRawTransaction", []string{hex.EncodeToString(raw)})
	if resp != nil {
		t.Errorf("expected success, got error: %v", resp)
	}
}

func TestRPC_BlockByHash_Success(t *testing.T) {
	ts, _ := buildTestHandler(t)
	// get height 0 hash first
	resp := rpcCall(t, ts, "onxc_blockByHeight", []uint64{0})
	hash := resp["hash"].(string)

	resp2 := rpcCall(t, ts, "onxc_blockByHash", []string{hash})
	if resp2["hash"] != hash {
		t.Errorf("expected hash %s, got %v", hash, resp2["hash"])
	}
}

func TestRPC_GetBalance_BadParams(t *testing.T) {
	ts, _ := buildTestHandler(t)
	resp := rpcCallErr(t, ts, "onxc_getBalance", []string{"nothex"})
	if resp == nil {
		t.Errorf("expected error")
	}
}

func TestRPC_GetTransactionCount_BadParams(t *testing.T) {
	ts, _ := buildTestHandler(t)
	resp := rpcCallErr(t, ts, "onxc_getTransactionCount", []string{"nothex"})
	if resp == nil {
		t.Errorf("expected error")
	}
}

// Minimal RPC Error struct for decoding
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func rpcCallErr(t *testing.T, ts *httptest.Server, method string, params interface{}) *rpcError {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	resp, err := http.Post(ts.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.Error
}

func TestRPC_SendRawTransaction(t *testing.T) {
	ts, _ := buildTestHandler(t)

	err := rpcCallErr(t, ts, "onxc_sendRawTransaction", []string{"badhex"})
	if err == nil {
		t.Errorf("expected error for bad hex")
	}

	// test decode tx fail
	err2 := rpcCallErr(t, ts, "onxc_sendRawTransaction", []string{"000000"})
	if err2 == nil {
		t.Errorf("expected error for bad gob")
	}

	// test pool reject (invalid signature)
	tx := &core.Transaction{Nonce: 1}
	raw, _ := rpc.GobEncodeTx(tx) // Also tests GobEncodeTx
	err3 := rpcCallErr(t, ts, "onxc_sendRawTransaction", []string{hex.EncodeToString(raw)})
	if err3 == nil {
		t.Errorf("expected error for pool reject")
	}
}

func TestRPC_FeeEstimate(t *testing.T) {
	ts, _ := buildTestHandler(t)

	err := rpcCallErr(t, ts, "onxc_feeEstimate", []int{0})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestBlockHeightRejectsNull(t *testing.T) {
	t.Run("Given null, When requesting a block, Then reject the height", func(t *testing.T) {
		// Given
		ts, _ := buildTestHandler(t)
		// When
		failure := rpcCallErr(t, ts, "onxc_blockByHeight", []any{nil})
		// Then
		if failure == nil || failure.Code != rpc.CodeInvalidParams {
			t.Fatalf("expected invalid params, got %v", failure)
		}
	})
}
