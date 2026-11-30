package oracle

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestOracle_SignedReportsAndRealSubmitRPC(t *testing.T) {
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	wUntrusted, _ := crypto.NewWallet()

	trusted := map[[crypto.AddressSize]byte][]byte{
		w1.Address: w1.PublicKey,
		w2.Address: w2.PublicKey,
	}

	now := time.Unix(1_750_000_000, 0)
	r1 := &OracleReport{Reporter: w1.Address, Pair: "ONXC-USD", Price: 1_500_000, Timestamp: now.Unix()}
	if err := r1.Sign(w1.PrivateKey); err != nil {
		t.Fatalf("Sign r1: %v", err)
	}
	r2 := &OracleReport{Reporter: w2.Address, Pair: "ONXC-USD", Price: 1_700_000, Timestamp: now.Unix() - 5}
	if err := r2.Sign(w2.PrivateKey); err != nil {
		t.Fatalf("Sign r2: %v", err)
	}

	price, err := AggregateSignedReports([]*OracleReport{r1, r2}, trusted, 60*time.Second, now)
	if err != nil || price != 1_600_000 {
		t.Fatalf("AggregateSignedReports: want 1600000, got %d (err=%v)", price, err)
	}

	// Tampered price with original signature must fail.
	rTampered := *r1
	rTampered.Price = 999_000_000
	if _, err := AggregateSignedReports([]*OracleReport{&rTampered}, trusted, 60*time.Second, now); err == nil {
		t.Fatal("expected forged price report to fail signature verification")
	}

	// Untrusted reporter must fail even with valid signature.
	rRogue := &OracleReport{Reporter: wUntrusted.Address, Pair: "ONXC-USD", Price: 1, Timestamp: now.Unix()}
	_ = rRogue.Sign(wUntrusted.PrivateKey)
	if _, err := AggregateSignedReports([]*OracleReport{rRogue}, trusted, 60*time.Second, now); err == nil {
		t.Fatal("expected untrusted reporter report to be rejected")
	}

	// Stale report must fail.
	rStale := &OracleReport{Reporter: w1.Address, Pair: "ONXC-USD", Price: 1_500_000, Timestamp: now.Add(-5 * time.Minute).Unix()}
	_ = rStale.Sign(w1.PrivateKey)
	if _, err := AggregateSignedReports([]*OracleReport{rStale}, trusted, 60*time.Second, now); err == nil {
		t.Fatal("expected stale oracle report to be rejected")
	}

	// Real SubmitTransaction posts JSON-RPC over HTTP and fails on unreachable endpoint.
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		var req map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"ok"}`))
	}))
	defer srv.Close()

	node := NewSignedNode("oracle-signed", 1000, srv.URL, w1)
	if err := node.SubmitTransaction("0x01", 1_600_000); err != nil {
		t.Fatalf("SubmitTransaction to test RPC failed: %v", err)
	}
	if !called {
		t.Fatal("SubmitTransaction returned nil without making any HTTP RPC request")
	}

	unreachable := NewSignedNode("oracle-bad", 1000, "http://127.0.0.1:1", w1)
	if err := unreachable.SubmitTransaction("0x01", 1_600_000); err == nil {
		t.Fatal("SubmitTransaction succeeded silently against closed port")
	}
}
