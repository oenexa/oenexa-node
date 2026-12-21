package rosetta_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oenexa/oenexa/internal/rosetta"
)

func TestSecurity_RosettaNegativeIndicesAndMalformedConstruction(t *testing.T) {
	ts, _, _, _, w := setupRosettaTestServer(t)
	netID := rosetta.NetworkIdentifier{
		Blockchain: "oenexa",
		Network:    "mainnet",
	}

	// 1. POST /block rejects negative block_identifier.index
	neg := int64(-5)
	resp, _ := postJSON(t, ts.URL+"/block", rosetta.BlockRequest{
		NetworkIdentifier: netID,
		BlockIdentifier:   rosetta.PartialBlockIdentifier{Index: &neg},
	})
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected non-200 error for negative /block index, got %d", resp.StatusCode)
	}

	// 2. POST /block/transaction rejects negative block_identifier.index
	resp, _ = postJSON(t, ts.URL+"/block/transaction", rosetta.BlockTransactionRequest{
		NetworkIdentifier: netID,
		BlockIdentifier:   rosetta.BlockIdentifier{Index: -1},
		TransactionIdentifier: rosetta.TransactionIdentifier{
			Hash: "0x0000000000000000000000000000000000000000000000000000000000000000",
		},
	})
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected non-200 error for negative /block/transaction index, got %d", resp.StatusCode)
	}

	// 3. POST /construction/combine rejects empty signatures slice
	resp, _ = postJSON(t, ts.URL+"/construction/combine", map[string]interface{}{
		"network_identifier":   netID,
		"unsigned_transaction": "deadbeef",
		"signatures":           []interface{}{},
	})
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected non-200 error for empty /construction/combine signatures, got %d", resp.StatusCode)
	}

	// 4. POST /construction/payloads rejects malformed negative metadata values
	_ = w
	resp, _ = postJSON(t, ts.URL+"/construction/payloads", map[string]interface{}{
		"network_identifier": netID,
		"operations": []map[string]interface{}{
			{
				"operation_identifier": map[string]int{"index": 0},
				"type":                 "TRANSFER",
				"account":              map[string]string{"address": "0x01"},
				"amount": map[string]interface{}{
					"value":    "-100",
					"currency": map[string]interface{}{"symbol": "ONXC", "decimals": 9},
				},
			},
		},
		"metadata": map[string]interface{}{
			"nonce":     -1,
			"gas_price": -5,
		},
	})
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected non-200 error for malformed negative /construction/payloads metadata, got %d", resp.StatusCode)
	}
}

func TestSecurity_RosettaNilEngineAndOversizedBody(t *testing.T) {
	h := rosetta.NewHandler(nil, nil, nil, nil, nil)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	netBody := `{"network_identifier":{"blockchain":"oenexa","network":"mainnet"}}`
	for _, route := range []string{"/network/status", "/account/balance", "/block"} {
		body := netBody
		switch route {
		case "/account/balance":
			body = `{"network_identifier":{"blockchain":"oenexa","network":"mainnet"},"account_identifier":{"address":"0x0000000000000000000000000000000000000000000000000000000000000001"}}`
		case "/block":
			body = `{"network_identifier":{"blockchain":"oenexa","network":"mainnet"},"block_identifier":{"index":0}}`
		}
		req := httptest.NewRequest(http.MethodPost, route, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code == 0 || w.Body.Len() == 0 {
			t.Fatalf("%s with nil engine produced empty response (code=%d)", route, w.Code)
		}
	}

	oversized := bytes.Repeat([]byte("a"), (4<<20)+64)
	req := httptest.NewRequest(http.MethodPost, "/network/status", bytes.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for oversized Rosetta body, got %d", w.Code)
	}
}
