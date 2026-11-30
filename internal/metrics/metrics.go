// Package metrics registers and exposes Prometheus metrics for the ONXC/OENEXA node.
package metrics

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// ─────────────────────────────────────────────────────────────────────────────
// Gauges and counters
// ─────────────────────────────────────────────────────────────────────────────

var (
	// ChainHeight is the current confirmed block height.
	ChainHeight = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "onxc",
		Name:      "chain_height",
		Help:      "Current confirmed block height.",
	})

	// PeerCount is the number of currently connected P2P peers.
	PeerCount = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "onxc",
		Name:      "peer_count",
		Help:      "Number of connected P2P peers.",
	})

	// MempoolSize is the number of pending transactions in the mempool.
	MempoolSize = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "onxc",
		Name:      "mempool_size",
		Help:      "Number of pending transactions in the mempool.",
	})

	// BlocksProduced is the total blocks produced by this validator.
	BlocksProduced = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "onxc",
		Name:      "blocks_produced_total",
		Help:      "Total blocks produced by this validator since startup.",
	})

	// TxProcessed is the total transactions included in committed blocks.
	TxProcessed = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "onxc",
		Name:      "transactions_processed_total",
		Help:      "Total transactions included in committed blocks since startup.",
	})

	// FeeBurned is the cumulative nano-ONXC burned via base-fee since startup.
	FeeBurned = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "onxc",
		Name:      "fee_burned_nano_onxc_total",
		Help:      "Cumulative nano-ONXC burned as base fee since startup.",
	})

	// BaseFee is the current block base fee in nano-ONXC/gas.
	BaseFee = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "onxc",
		Name:      "base_fee_nano_onxc",
		Help:      "Current block base fee in nano-ONXC per gas.",
	})

	// BlockProductionDuration tracks block-building latency.
	BlockProductionDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: "onxc",
		Name:      "block_production_duration_seconds",
		Help:      "Time taken to build and commit each block.",
		Buckets:   prometheus.DefBuckets,
	})

	// RPCRequests is the total JSON-RPC requests received.
	RPCRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "onxc",
		Name:      "rpc_requests_total",
		Help:      "Total JSON-RPC requests received, labeled by method.",
	}, []string{"method"})

	// RPCErrors is the total JSON-RPC errors returned.
	RPCErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "onxc",
		Name:      "rpc_errors_total",
		Help:      "Total JSON-RPC errors returned, labeled by method.",
	}, []string{"method"})

	// ConsensusRound is the BFT round of the most recently committed block.
	ConsensusRound = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "onxc",
		Name:      "consensus_round",
		Help:      "Consensus round of the latest committed block.",
	})

	// LatestBlockTimestamp is the Unix timestamp (seconds) of the latest committed block.
	LatestBlockTimestamp = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "onxc",
		Name:      "latest_block_timestamp_seconds",
		Help:      "Unix timestamp in seconds of the latest committed block.",
	})
)

// ─────────────────────────────────────────────────────────────────────────────
// Server
// ─────────────────────────────────────────────────────────────────────────────

func newMetricsServer(addr string) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	okHandler := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
	mux.HandleFunc("/healthz", okHandler)
	mux.HandleFunc("/livez", okHandler)

	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
	}
}

// Serve starts an HTTP server that exposes Prometheus metrics at /metrics.
// It blocks until ctx is canceled (or ListenAndServe returns on fatal bind error)
// and the HTTP server shuts down cleanly.
func Serve(ctx context.Context, addr string) {
	srv := newMetricsServer(addr)

	listenDone := make(chan struct{})
	shutDone := make(chan struct{})
	go func() {
		defer close(shutDone)
		select {
		case <-ctx.Done():
			shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutCtx)
		case <-listenDone:
		}
	}()

	log.Printf("[metrics] Prometheus endpoint listening on http://%s/metrics", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("[metrics] server error: %v", err)
	}
	close(listenDone)
	<-shutDone
}
