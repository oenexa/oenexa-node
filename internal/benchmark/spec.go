// Package benchmark implements Policy Section 21 reproducible performance
// benchmarks across execution, multi-validator BFT finality, libp2p propagation,
// state/snapshot synchronization, LevelDB archive vs. pruned storage, and cold startup.
package benchmark

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// BenchConfig parameterizes a reproducible benchmark suite run.
type BenchConfig struct {
	Validators       int           `json:"validators"`
	Blocks           int           `json:"blocks"`
	TxsPerBlock      int           `json:"txs_per_block"`
	SnapshotAccounts int           `json:"snapshot_accounts"`
	RetainBlocks     uint64        `json:"retain_blocks"`
	NetDelay         time.Duration `json:"net_delay_ns"`
	NetProfileLabel  string        `json:"net_profile"`
	Quick            bool          `json:"quick"`
}

// DefaultConfig returns the standard Policy Section 21 multi-node benchmark profile.
func DefaultConfig() BenchConfig {
	return BenchConfig{
		Validators:       4,
		Blocks:           5,
		TxsPerBlock:      25,
		SnapshotAccounts: 100,
		RetainBlocks:     2,
		NetDelay:         0,
		NetProfileLabel:  "127.0.0.1 loopback (libp2p Noise+Yamux+GossipSub, 0ms added RTT)",
	}
}

// QuickConfig returns a fast benchmark profile used in smoke verification tests.
func QuickConfig() BenchConfig {
	return BenchConfig{
		Validators:       4,
		Blocks:           2,
		TxsPerBlock:      10,
		SnapshotAccounts: 32,
		RetainBlocks:     1,
		NetDelay:         0,
		NetProfileLabel:  "127.0.0.1 loopback quick smoke profile",
		Quick:            true,
	}
}

// Validate checks configuration bounds before running benchmarks.
func (c BenchConfig) Validate() error {
	if c.Validators < 1 || c.Validators > 16 {
		return fmt.Errorf("validators must be in [1, 16], got %d", c.Validators)
	}
	if c.Blocks < 1 || c.Blocks > 200 {
		return fmt.Errorf("blocks must be in [1, 200], got %d", c.Blocks)
	}
	if c.TxsPerBlock < 1 || c.TxsPerBlock > 2000 {
		return fmt.Errorf("txs_per_block must be in [1, 2000], got %d", c.TxsPerBlock)
	}
	if c.SnapshotAccounts < 4 || c.SnapshotAccounts > 10_000 {
		return fmt.Errorf("snapshot_accounts must be in [4, 10000], got %d", c.SnapshotAccounts)
	}
	if c.RetainBlocks == 0 {
		return errors.New("retain_blocks must be >= 1")
	}
	if c.NetDelay < 0 || c.NetDelay > 2*time.Second {
		return fmt.Errorf("net_delay must be in [0, 2s], got %v", c.NetDelay)
	}
	return nil
}

// HardwareInfo documents the exact host environment for benchmark reproducibility.
type HardwareInfo struct {
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	GoVersion   string `json:"go_version"`
	CPUCores    int    `json:"cpu_cores"`
	CPUModel    string `json:"cpu_model"`
	TotalRAMMiB uint64 `json:"total_ram_mib,omitempty"`
	Hostname    string `json:"hostname,omitempty"`
}

// LatencyStats summarizes measured timing distributions in milliseconds.
type LatencyStats struct {
	Samples int     `json:"samples"`
	AvgMs   float64 `json:"avg_ms"`
	P50Ms   float64 `json:"p50_ms"`
	P95Ms   float64 `json:"p95_ms"`
	MaxMs   float64 `json:"max_ms"`
}

// ResourceMetrics captures CPU, Go heap memory, and goroutine deltas for a phase.
type ResourceMetrics struct {
	WallDurationMs float64 `json:"wall_duration_ms"`
	CPUUtilPct     float64 `json:"cpu_util_pct"`
	CPUTimeMs      float64 `json:"cpu_time_ms"`
	HeapAllocMiB   float64 `json:"heap_alloc_mib"`
	TotalAllocMiB  float64 `json:"total_alloc_mib"`
	PeakGoroutines int     `json:"goroutines_delta"`
}

// ExecutionMetrics records pure state execution TPS (sequential vs. parallel).
type ExecutionMetrics struct {
	BatchSize        int     `json:"batch_size"`
	SequentialTPS    float64 `json:"sequential_tps"`
	SequentialMs     float64 `json:"sequential_ms"`
	ParallelTPS      float64 `json:"parallel_tps"`
	ParallelMs       float64 `json:"parallel_ms"`
	ParallelSpeedupX float64 `json:"parallel_speedup_x"`
}

// ClusterMetrics captures multi-validator libp2p BFT consensus + LevelDB pipeline performance.
type ClusterMetrics struct {
	Validators           int             `json:"validators"`
	CommittedBlocks      int             `json:"committed_blocks"`
	CommittedTxs         int             `json:"committed_txs"`
	PipelineTPS          float64         `json:"pipeline_tps"`
	TxLatency            LatencyStats    `json:"tx_latency"`
	FinalityLatency      LatencyStats    `json:"finality_latency"`
	BlockPropagation     LatencyStats    `json:"block_propagation"`
	PureExecMsPerBlock   float64         `json:"pure_exec_ms_per_block"`
	ConsensusOverheadMs  float64         `json:"consensus_overhead_ms_per_block"`
	ConsensusOverheadPct float64         `json:"consensus_overhead_pct"`
	BlockWireBytesAvg    int             `json:"block_wire_bytes_avg"`
	TxWireBytesAvg       int             `json:"tx_wire_bytes_avg"`
	VoteWireBytesAvg     int             `json:"vote_wire_bytes_avg"`
	ClusterNetworkMBps   float64         `json:"cluster_network_mb_per_s"`
	Resources            ResourceMetrics `json:"resources"`
}

// SyncMetrics measures block-by-block stream sync vs. verifiable state snapshot sync.
type SyncMetrics struct {
	BlockSyncBlocks       int     `json:"block_sync_blocks"`
	BlockSyncMs           float64 `json:"block_sync_ms"`
	BlockSyncBlocksPerSec float64 `json:"block_sync_blocks_per_s"`
	SnapshotAccounts      int     `json:"snapshot_accounts"`
	SnapshotBundleBytes   int     `json:"snapshot_bundle_bytes"`
	SnapshotSyncMs        float64 `json:"snapshot_sync_ms"`
	SnapshotAcctsPerSec   float64 `json:"snapshot_accounts_per_s"`
	SpeedupFactorX        float64 `json:"snapshot_speedup_x"`
}

// StorageMetrics measures LevelDB archive vs. pruned storage growth, disk write throughput, and startup.
type StorageMetrics struct {
	BlocksWritten        int     `json:"blocks_written"`
	DiskWriteMBps        float64 `json:"disk_write_mb_per_s"`
	ArchiveTotalBytes    int64   `json:"archive_total_bytes"`
	ArchiveBytesPerBlock float64 `json:"archive_bytes_per_block"`
	PrunedBlocksRemoved  int     `json:"pruned_blocks_removed"`
	PrunedTotalBytes     int64   `json:"pruned_total_bytes"`
	SpaceSavedPct        float64 `json:"space_saved_pct"`
	ColdStartupMs        float64 `json:"cold_startup_ms"`
}

// SuiteReport holds all Policy Section 21 benchmark results and metadata.
type SuiteReport struct {
	SchemaVersion  int              `json:"schema_version"`
	GeneratedAtUTC string           `json:"generated_at_utc"`
	TotalDurationS float64          `json:"total_duration_s"`
	Config         BenchConfig      `json:"config"`
	Hardware       HardwareInfo     `json:"hardware"`
	Execution      ExecutionMetrics `json:"execution"`
	Cluster        ClusterMetrics   `json:"cluster"`
	Sync           SyncMetrics      `json:"sync"`
	Storage        StorageMetrics   `json:"storage"`
}

// MetricDelta captures Baseline vs. Updated percentage comparisons.
type MetricDelta struct {
	Category string  `json:"category"`
	Name     string  `json:"name"`
	Unit     string  `json:"unit"`
	Baseline float64 `json:"baseline"`
	Updated  float64 `json:"updated"`
	DeltaPct float64 `json:"delta_pct"`
}

// DetectHardware collects real host OS, CPU, and memory attributes without external shells.
func DetectHardware() HardwareInfo {
	info := HardwareInfo{
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		GoVersion: runtime.Version(),
		CPUCores:  runtime.NumCPU(),
		CPUModel:  strings.TrimSpace(os.Getenv("PROCESSOR_IDENTIFIER")),
	}
	if h, err := os.Hostname(); err == nil {
		info.Hostname = h
	}
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.ToLower(line), "model name") {
				if parts := strings.SplitN(line, ":", 2); len(parts) == 2 {
					info.CPUModel = strings.TrimSpace(parts[1])
					break
				}
			}
		}
	}
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "MemTotal:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if kb, pErr := strconv.ParseUint(fields[1], 10, 64); pErr == nil {
						info.TotalRAMMiB = kb / 1024
					}
				}
				break
			}
		}
	}
	if info.CPUModel == "" {
		info.CPUModel = fmt.Sprintf("%s/%s (%d logical CPUs)", runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	}
	return info
}
