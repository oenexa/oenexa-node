package benchmark

import (
	"bytes"
	"encoding/gob"
	"io/fs"
	"math"
	"path/filepath"
	"runtime"
	"sort"
	"time"
)

func measureResources(fn func() error) (ResourceMetrics, error) {
	runtime.GC()
	var mBefore, mAfter runtime.MemStats
	runtime.ReadMemStats(&mBefore)
	gBefore := runtime.NumGoroutine()
	cpuBefore, cpuBeforeErr := processCPUTime()
	t0 := time.Now()

	err := fn()

	wall := time.Since(t0)
	cpuAfter, cpuAfterErr := processCPUTime()
	runtime.ReadMemStats(&mAfter)
	gAfter := runtime.NumGoroutine()

	wallMs := wall.Seconds() * 1000
	var cpuMs, cpuPct float64
	if cpuBeforeErr == nil && cpuAfterErr == nil && cpuAfter >= cpuBefore && wall > 0 {
		cpuDelta := cpuAfter - cpuBefore
		cpuMs = cpuDelta.Seconds() * 1000
		cores := float64(runtime.NumCPU())
		if cores > 0 {
			cpuPct = (cpuDelta.Seconds() / (wall.Seconds() * cores)) * 100
		}
	}

	var heapDiffMiB float64
	if mAfter.HeapAlloc >= mBefore.HeapAlloc {
		heapDiffMiB = float64(mAfter.HeapAlloc-mBefore.HeapAlloc) / (1024 * 1024)
	}
	var totalAllocMiB float64
	if mAfter.TotalAlloc >= mBefore.TotalAlloc {
		totalAllocMiB = float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / (1024 * 1024)
	}

	return ResourceMetrics{
		WallDurationMs: round2(wallMs),
		CPUUtilPct:     round2(cpuPct),
		CPUTimeMs:      round2(cpuMs),
		HeapAllocMiB:   round2(heapDiffMiB),
		TotalAllocMiB:  round2(totalAllocMiB),
		PeakGoroutines: gAfter - gBefore,
	}, err
}

func computeLatencyStats(samples []time.Duration) LatencyStats {
	if len(samples) == 0 {
		return LatencyStats{}
	}
	sorted := make([]time.Duration, len(samples))
	copy(sorted, samples)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	var sum time.Duration
	for _, s := range sorted {
		sum += s
	}
	n := len(sorted)
	avgMs := (sum.Seconds() * 1000) / float64(n)
	p50 := sorted[(n-1)*50/100].Seconds() * 1000
	p95 := sorted[(n-1)*95/100].Seconds() * 1000
	maxMs := sorted[n-1].Seconds() * 1000

	return LatencyStats{
		Samples: n,
		AvgMs:   round2(avgMs),
		P50Ms:   round2(p50),
		P95Ms:   round2(p95),
		MaxMs:   round2(maxMs),
	}
}

func dirSizeBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

func gobEncodedLen(v any) int {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(v); err != nil {
		return 0
	}
	return buf.Len()
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func round3(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1000) / 1000
}
