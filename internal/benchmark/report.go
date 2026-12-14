package benchmark

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RunSuite executes all Policy Section 21 benchmark phases and returns a populated report.
func RunSuite(ctx context.Context, cfg BenchConfig) (*SuiteReport, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.NetProfileLabel == "" {
		cfg.NetProfileLabel = fmt.Sprintf("127.0.0.1 loopback (libp2p Noise+Yamux+GossipSub, %v added delay)", cfg.NetDelay)
	}

	suiteStart := time.Now()

	execMetrics, err := runExecutionBenchmark(cfg)
	if err != nil {
		return nil, fmt.Errorf("execution benchmark: %w", err)
	}
	clusterMetrics, err := runClusterBenchmark(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("cluster benchmark: %w", err)
	}
	syncMetrics, storageMetrics, err := runStorageAndSyncBenchmarks(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("storage/sync benchmark: %w", err)
	}

	return &SuiteReport{
		SchemaVersion:  1,
		GeneratedAtUTC: time.Now().UTC().Format(time.RFC3339),
		TotalDurationS: round2(time.Since(suiteStart).Seconds()),
		Config:         cfg,
		Hardware:       DetectHardware(),
		Execution:      execMetrics,
		Cluster:        clusterMetrics,
		Sync:           syncMetrics,
		Storage:        storageMetrics,
	}, nil
}

// SaveJSON writes report to disk atomically with restrictive permissions.
func SaveJSON(path string, r *SuiteReport) error {
	clean := filepath.Clean(path)
	if dir := filepath.Dir(clean); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(clean, data, 0o600)
}

// LoadJSON reads a previously saved benchmark report for baseline vs. updated comparison.
func LoadJSON(path string) (*SuiteReport, error) {
	clean := filepath.Clean(path)
	data, err := os.ReadFile(clean) // #nosec G304 -- user-supplied baseline JSON path
	if err != nil {
		return nil, err
	}
	var r SuiteReport
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// CompareReports computes exact baseline vs. updated deltas across measured metrics.
func CompareReports(baseline, updated *SuiteReport) []MetricDelta {
	if baseline == nil || updated == nil {
		return nil
	}
	pair := func(cat, name, unit string, bVal, uVal float64) MetricDelta {
		var delta float64
		if bVal != 0 {
			delta = ((uVal - bVal) / bVal) * 100
		}
		return MetricDelta{
			Category: cat,
			Name:     name,
			Unit:     unit,
			Baseline: round2(bVal),
			Updated:  round2(uVal),
			DeltaPct: round2(delta),
		}
	}
	return []MetricDelta{
		pair("Execution", "Sequential State TPS", "tx/s", baseline.Execution.SequentialTPS, updated.Execution.SequentialTPS),
		pair("Execution", "Parallel State TPS", "tx/s", baseline.Execution.ParallelTPS, updated.Execution.ParallelTPS),
		pair("Cluster BFT", "Multi-Validator Pipeline TPS", "tx/s", baseline.Cluster.PipelineTPS, updated.Cluster.PipelineTPS),
		pair("Cluster BFT", "Tx Finality Latency (Avg)", "ms", baseline.Cluster.TxLatency.AvgMs, updated.Cluster.TxLatency.AvgMs),
		pair("Cluster BFT", "Block Finality Latency (Avg)", "ms", baseline.Cluster.FinalityLatency.AvgMs, updated.Cluster.FinalityLatency.AvgMs),
		pair("Cluster BFT", "P2P Block Propagation (Avg)", "ms", baseline.Cluster.BlockPropagation.AvgMs, updated.Cluster.BlockPropagation.AvgMs),
		pair("Cluster BFT", "Consensus Overhead Share", "%", baseline.Cluster.ConsensusOverheadPct, updated.Cluster.ConsensusOverheadPct),
		pair("Resources", "Cluster CPU Utilization", "%", baseline.Cluster.Resources.CPUUtilPct, updated.Cluster.Resources.CPUUtilPct),
		pair("Resources", "Cluster Heap Delta", "MiB", baseline.Cluster.Resources.HeapAllocMiB, updated.Cluster.Resources.HeapAllocMiB),
		pair("Network", "Cluster P2P Bandwidth", "MB/s", baseline.Cluster.ClusterNetworkMBps, updated.Cluster.ClusterNetworkMBps),
		pair("Sync", "Block-by-Block Sync Duration", "ms", baseline.Sync.BlockSyncMs, updated.Sync.BlockSyncMs),
		pair("Sync", "Verified Snapshot Sync Duration", "ms", baseline.Sync.SnapshotSyncMs, updated.Sync.SnapshotSyncMs),
		pair("Storage", "LevelDB Disk Write Throughput", "MB/s", baseline.Storage.DiskWriteMBps, updated.Storage.DiskWriteMBps),
		pair("Storage", "Archive Footprint", "bytes", float64(baseline.Storage.ArchiveTotalBytes), float64(updated.Storage.ArchiveTotalBytes)),
		pair("Storage", "Pruned+Compacted Footprint", "bytes", float64(baseline.Storage.PrunedTotalBytes), float64(updated.Storage.PrunedTotalBytes)),
		pair("Storage", "Cold Node Startup Recovery", "ms", baseline.Storage.ColdStartupMs, updated.Storage.ColdStartupMs),
	}
}

// FormatMarkdown renders a Policy Section 21 compliant benchmark report.
func FormatMarkdown(r *SuiteReport, baseline *SuiteReport) string {
	var b strings.Builder
	b.WriteString("# ONX Chain (`oenexa-node`) — Benchmark Report (Policy Section 21)\n\n")
	fmt.Fprintf(&b, "- **Generated (UTC):** `%s`\n", r.GeneratedAtUTC)
	fmt.Fprintf(&b, "- **Total Suite Duration:** `%.2fs`\n", r.TotalDurationS)
	fmt.Fprintf(&b, "- **Hardware Configuration:** `%s/%s`, `%d` logical CPUs, CPU `%s`", r.Hardware.OS, r.Hardware.Arch, r.Hardware.CPUCores, r.Hardware.CPUModel)
	if r.Hardware.TotalRAMMiB > 0 {
		fmt.Fprintf(&b, ", RAM `%d MiB`", r.Hardware.TotalRAMMiB)
	}
	fmt.Fprintf(&b, ", `%s`\n", r.Hardware.GoVersion)
	fmt.Fprintf(&b, "- **Validator Count:** `%d` ML-DSA-65 BFT validators (`%d` VotingPower each) + `1` observer\n", r.Config.Validators, 1)
	fmt.Fprintf(&b, "- **Network Conditions:** `%s`\n", r.Config.NetProfileLabel)
	fmt.Fprintf(&b, "- **Transaction Workload:** `%d` blocks x `%d` signed ML-DSA-65 transfers (`%d` total txs); `%d` accounts in state snapshot\n\n",
		r.Config.Blocks, r.Config.TxsPerBlock, r.Cluster.CommittedTxs, r.Sync.SnapshotAccounts)

	b.WriteString("## 1. Measured Results\n\n")
	b.WriteString("| Domain | Metric | Observed Value | Details |\n")
	b.WriteString("|:---|:---|:---|:---|\n")
	fmt.Fprintf(&b, "| Execution | Sequential `ApplyBlock` TPS | **%.2f tx/s** | %.2f ms for %d signed txs |\n", r.Execution.SequentialTPS, r.Execution.SequentialMs, r.Execution.BatchSize)
	fmt.Fprintf(&b, "| Execution | Parallel `ApplyBlockParallel` TPS | **%.2f tx/s** | %.2f ms (%.2fx vs sequential) |\n", r.Execution.ParallelTPS, r.Execution.ParallelMs, r.Execution.ParallelSpeedupX)
	fmt.Fprintf(&b, "| Cluster BFT | End-to-End Multi-Node Pipeline TPS | **%.2f tx/s** | %d validators, %d blocks, LevelDB persistence |\n", r.Cluster.PipelineTPS, r.Cluster.Validators, r.Cluster.CommittedBlocks)
	fmt.Fprintf(&b, "| Latency | Transaction Finality Latency | **%.2f ms** avg | p50=%.2f ms, p95=%.2f ms, max=%.2f ms |\n", r.Cluster.TxLatency.AvgMs, r.Cluster.TxLatency.P50Ms, r.Cluster.TxLatency.P95Ms, r.Cluster.TxLatency.MaxMs)
	fmt.Fprintf(&b, "| Latency | BFT Block Finality Latency | **%.2f ms** avg | p50=%.2f ms, p95=%.2f ms, max=%.2f ms |\n", r.Cluster.FinalityLatency.AvgMs, r.Cluster.FinalityLatency.P50Ms, r.Cluster.FinalityLatency.P95Ms, r.Cluster.FinalityLatency.MaxMs)
	fmt.Fprintf(&b, "| Propagation | P2P Block Dissemination (GossipSub) | **%.2f ms** avg | p95=%.2f ms, max=%.2f ms (%d peer samples) |\n", r.Cluster.BlockPropagation.AvgMs, r.Cluster.BlockPropagation.P95Ms, r.Cluster.BlockPropagation.MaxMs, r.Cluster.BlockPropagation.Samples)
	fmt.Fprintf(&b, "| Consensus | BFT + ML-DSA-65 + Disk Overhead | **%.2f%%** | Finality=%.2f ms vs Pure Exec=%.3f ms/block (+%.2f ms) |\n", r.Cluster.ConsensusOverheadPct, r.Cluster.FinalityLatency.AvgMs, r.Cluster.PureExecMsPerBlock, r.Cluster.ConsensusOverheadMs)
	fmt.Fprintf(&b, "| Network | Cluster Wire Bandwidth | **%.2f MB/s** | avg blk=%d B, tx=%d B, vote=%d B |\n", r.Cluster.ClusterNetworkMBps, r.Cluster.BlockWireBytesAvg, r.Cluster.TxWireBytesAvg, r.Cluster.VoteWireBytesAvg)
	fmt.Fprintf(&b, "| CPU / Memory | Cluster Process Utilization | **%.2f%% CPU** | %.2f ms CPU, heap delta=%.2f MiB, total alloc=%.2f MiB |\n", r.Cluster.Resources.CPUUtilPct, r.Cluster.Resources.CPUTimeMs, r.Cluster.Resources.HeapAllocMiB, r.Cluster.Resources.TotalAllocMiB)
	fmt.Fprintf(&b, "| State Sync | Block-by-Block `/oenexa/sync/1.0.0` | **%.2f ms** | %.2f blocks/s across %d blocks |\n", r.Sync.BlockSyncMs, r.Sync.BlockSyncBlocksPerSec, r.Sync.BlockSyncBlocks)
	fmt.Fprintf(&b, "| State Sync | Snapshot `/oenexa/snapshot/1.0.0` | **%.2f ms** | %.2f accts/s (%d accounts, %d B bundle, %.2fx speedup) |\n", r.Sync.SnapshotSyncMs, r.Sync.SnapshotAcctsPerSec, r.Sync.SnapshotAccounts, r.Sync.SnapshotBundleBytes, r.Sync.SpeedupFactorX)
	fmt.Fprintf(&b, "| Storage | LevelDB Disk Throughput & Growth | **%.2f MB/s** | Archive=%d B (%.0f B/blk) -> Pruned=%d B (%.2f%% saved) |\n", r.Storage.DiskWriteMBps, r.Storage.ArchiveTotalBytes, r.Storage.ArchiveBytesPerBlock, r.Storage.PrunedTotalBytes, r.Storage.SpaceSavedPct)
	fmt.Fprintf(&b, "| Startup | Cold LevelDB + Integrity Recovery | **%.2f ms** | Open + LoadState + VerifyChainIntegrity |\n\n", r.Storage.ColdStartupMs)

	b.WriteString("## 2. Feature Comparison (Baseline Mode vs. Optimized / Updated Mode)\n\n")
	b.WriteString("| Mechanism | Baseline Result | Updated / Optimized Result | Measured Impact |\n")
	b.WriteString("|:---|:---|:---|:---|\n")
	fmt.Fprintf(&b, "| Execution Engine | Sequential: `%.2f tx/s` (`%.2f ms`) | Parallel: `%.2f tx/s` (`%.2f ms`) | **%.2fx throughput** |\n",
		r.Execution.SequentialTPS, r.Execution.SequentialMs, r.Execution.ParallelTPS, r.Execution.ParallelMs, r.Execution.ParallelSpeedupX)
	fmt.Fprintf(&b, "| State Synchronization | Block-by-Block: `%.2f ms` | Verifiable Snapshot: `%.2f ms` | **%.2fx faster catch-up** |\n",
		r.Sync.BlockSyncMs, r.Sync.SnapshotSyncMs, r.Sync.SpeedupFactorX)
	fmt.Fprintf(&b, "| LevelDB Storage Mode | Archive: `%d bytes` | Pruned + Compacted (`retain=%d`): `%d bytes` | **%.2f%% smaller** |\n\n",
		r.Storage.ArchiveTotalBytes, r.Config.RetainBlocks, r.Storage.PrunedTotalBytes, r.Storage.SpaceSavedPct)

	if baseline != nil {
		b.WriteString("## 3. Baseline vs. Updated Run Comparison\n\n")
		fmt.Fprintf(&b, "Comparing baseline captured `%s` (%s) against updated run captured `%s` (%s):\n\n",
			baseline.GeneratedAtUTC, baseline.Config.NetProfileLabel, r.GeneratedAtUTC, r.Config.NetProfileLabel)
		b.WriteString("| Category | Metric | Baseline | Updated | Delta |\n")
		b.WriteString("|:---|:---|---:|---:|---:|\n")
		for _, d := range CompareReports(baseline, r) {
			fmt.Fprintf(&b, "| %s | %s (%s) | %.2f | %.2f | %+.2f%% |\n", d.Category, d.Name, d.Unit, d.Baseline, d.Updated, d.DeltaPct)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
