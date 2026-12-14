package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnxBenchCLIQuickWithOutputsAndBaseline(t *testing.T) {
	dir := t.TempDir()
	baseJSON := filepath.Join(dir, "baseline.json")
	updJSON := filepath.Join(dir, "updated.json")
	mdPath := filepath.Join(dir, "BENCHMARKS.md")

	var out1 bytes.Buffer
	if err := run([]string{
		"-validators=2", "-blocks=2", "-txs=5", "-accounts=10", "-retain=1",
		"-out-json", baseJSON,
	}, &out1); err != nil {
		t.Fatalf("baseline run failed: %v", err)
	}
	if !strings.Contains(out1.String(), "Benchmark Report") {
		t.Fatalf("unexpected CLI stdout:\n%s", out1.String())
	}

	var out2 bytes.Buffer
	if err := run([]string{
		"-validators=2", "-blocks=2", "-txs=5", "-accounts=10", "-retain=1",
		"-baseline", baseJSON, "-out-json", updJSON, "-out-md", mdPath,
	}, &out2); err != nil {
		t.Fatalf("comparison run failed: %v", err)
	}
	mdBytes, err := os.ReadFile(mdPath) // #nosec G304 -- temp test file path
	if err != nil {
		t.Fatalf("ReadFile md: %v", err)
	}
	if !strings.Contains(string(mdBytes), "Baseline vs. Updated Run Comparison") {
		t.Fatalf("expected comparison table in markdown:\n%s", string(mdBytes))
	}
}
