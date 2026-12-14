package benchmark

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBenchConfigValidate(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig should validate cleanly: %v", err)
	}
	bad := cfg
	bad.Validators = 0
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for Validators=0")
	}
	bad = cfg
	bad.NetDelay = -1 * time.Millisecond
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for negative NetDelay")
	}
	bad = cfg
	bad.RetainBlocks = 0
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for RetainBlocks=0")
	}
}

func TestLatencyStatsAndComparison(t *testing.T) {
	samples := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 30 * time.Millisecond, 40 * time.Millisecond}
	stats := computeLatencyStats(samples)
	if stats.Samples != 4 || stats.AvgMs != 25 || stats.MaxMs != 40 {
		t.Fatalf("unexpected latency stats: %+v", stats)
	}

	b := &SuiteReport{
		GeneratedAtUTC: "2026-12-14T00:00:00Z",
		Config:         QuickConfig(),
		Execution:      ExecutionMetrics{SequentialTPS: 100, ParallelTPS: 200},
		Storage:        StorageMetrics{ArchiveTotalBytes: 1000, PrunedTotalBytes: 500},
	}
	u := &SuiteReport{
		GeneratedAtUTC: "2026-12-14T00:05:00Z",
		Config:         QuickConfig(),
		Execution:      ExecutionMetrics{SequentialTPS: 150, ParallelTPS: 250},
		Storage:        StorageMetrics{ArchiveTotalBytes: 1000, PrunedTotalBytes: 400},
	}
	deltas := CompareReports(b, u)
	if len(deltas) == 0 {
		t.Fatal("expected non-empty metric deltas")
	}
	if deltas[0].DeltaPct != 50 {
		t.Fatalf("expected +50%% sequential TPS delta, got %+v", deltas[0])
	}
	md := FormatMarkdown(u, b)
	if !strings.Contains(md, "Baseline vs. Updated Run Comparison") || !strings.Contains(md, "+50.00%") {
		t.Fatalf("unexpected markdown comparison output:\n%s", md)
	}
}

func TestRunSuiteQuickEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cfg := QuickConfig()
	cfg.Blocks = 2
	cfg.TxsPerBlock = 8
	cfg.SnapshotAccounts = 16
	cfg.RetainBlocks = 1

	rep, err := RunSuite(ctx, cfg)
	if err != nil {
		t.Fatalf("RunSuite: %v", err)
	}
	if rep.Hardware.CPUCores < 1 || rep.Hardware.GoVersion == "" {
		t.Fatalf("invalid Hardware info: %+v", rep.Hardware)
	}
	if rep.Execution.SequentialTPS <= 0 || rep.Execution.ParallelTPS <= 0 {
		t.Fatalf("expected non-zero execution TPS: %+v", rep.Execution)
	}
	if rep.Cluster.CommittedBlocks != 2 || rep.Cluster.CommittedTxs != 16 || rep.Cluster.PipelineTPS <= 0 {
		t.Fatalf("unexpected cluster metrics: %+v", rep.Cluster)
	}
	if rep.Cluster.FinalityLatency.Samples != 2 || rep.Cluster.BlockPropagation.Samples == 0 {
		t.Fatalf("expected finality & propagation samples: fin=%+v prop=%+v", rep.Cluster.FinalityLatency, rep.Cluster.BlockPropagation)
	}
	if rep.Sync.BlockSyncMs <= 0 || rep.Sync.SnapshotSyncMs <= 0 || rep.Sync.SnapshotBundleBytes <= 0 {
		t.Fatalf("expected non-zero sync metrics: %+v", rep.Sync)
	}
	if rep.Storage.ArchiveTotalBytes <= 0 || rep.Storage.PrunedTotalBytes <= 0 || rep.Storage.ColdStartupMs <= 0 {
		t.Fatalf("expected non-zero storage metrics: %+v", rep.Storage)
	}

	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "bench.json")
	if err := SaveJSON(jsonPath, rep); err != nil {
		t.Fatalf("SaveJSON: %v", err)
	}
	loaded, err := LoadJSON(jsonPath)
	if err != nil {
		t.Fatalf("LoadJSON: %v", err)
	}
	if loaded.Cluster.PipelineTPS != rep.Cluster.PipelineTPS {
		t.Fatalf("loaded JSON mismatch: got %v want %v", loaded.Cluster.PipelineTPS, rep.Cluster.PipelineTPS)
	}
}
