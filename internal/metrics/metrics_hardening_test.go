package metrics

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMetricsHardening_ServerAndProbes(t *testing.T) {
	if ConsensusRound == nil {
		t.Fatal("ConsensusRound gauge is nil")
	}
	if LatestBlockTimestamp == nil {
		t.Fatal("LatestBlockTimestamp gauge is nil")
	}
	ConsensusRound.Set(2)
	LatestBlockTimestamp.Set(1700000000)

	srv := newMetricsServer("127.0.0.1:0")
	if srv.ReadHeaderTimeout <= 0 || srv.ReadHeaderTimeout > 10*time.Second {
		t.Fatalf("expected bounded ReadHeaderTimeout on metrics server, got %v", srv.ReadHeaderTimeout)
	}

	for _, path := range []string{"/healthz", "/livez", "/metrics"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		srv.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d", path, rec.Code)
		}
	}
}
