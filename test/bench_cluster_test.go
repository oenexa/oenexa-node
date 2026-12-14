package test_test

import (
	"context"
	"io"
	"log"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/benchmark"
)

// BenchmarkCluster_MultiNodePolicySuite executes an end-to-end 4-validator BFT,
// libp2p propagation, state/snapshot sync, and LevelDB archive/pruned benchmark.
func BenchmarkCluster_MultiNodePolicySuite(b *testing.B) {
	origLog := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(origLog)

	cfg := benchmark.QuickConfig()
	cfg.Blocks = 2
	cfg.TxsPerBlock = 15
	cfg.SnapshotAccounts = 40

	b.ReportAllocs()
	var sumTPS, sumFinMs, sumPropMs, sumSnapMs, sumStartMs float64
	for i := 0; i < b.N; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		rep, err := benchmark.RunSuite(ctx, cfg)
		cancel()
		if err != nil {
			b.Fatalf("RunSuite: %v", err)
		}
		sumTPS += rep.Cluster.PipelineTPS
		sumFinMs += rep.Cluster.FinalityLatency.AvgMs
		sumPropMs += rep.Cluster.BlockPropagation.AvgMs
		sumSnapMs += rep.Sync.SnapshotSyncMs
		sumStartMs += rep.Storage.ColdStartupMs
	}
	if b.N > 0 {
		n := float64(b.N)
		b.ReportMetric(sumTPS/n, "cluster-tx/s")
		b.ReportMetric(sumFinMs/n, "ms/finality")
		b.ReportMetric(sumPropMs/n, "ms/prop")
		b.ReportMetric(sumSnapMs/n, "ms/snap-sync")
		b.ReportMetric(sumStartMs/n, "ms/startup")
	}
}
