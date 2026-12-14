// Command onx-bench executes the reproducible Policy Section 21 benchmark suite
// for ONX Chain (oenexa-node) and writes JSON and Markdown reports.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/oenexa/oenexa/internal/benchmark"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "onx-bench error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("onx-bench", flag.ContinueOnError)
	fs.SetOutput(out)

	def := benchmark.DefaultConfig()
	validators := fs.Int("validators", def.Validators, "number of BFT validator nodes")
	blocks := fs.Int("blocks", def.Blocks, "number of committed blocks to benchmark")
	txs := fs.Int("txs", def.TxsPerBlock, "signed ML-DSA-65 transfers per block")
	accounts := fs.Int("accounts", def.SnapshotAccounts, "accounts included in state snapshot sync")
	retain := fs.Uint64("retain", def.RetainBlocks, "blocks retained during pruned-mode benchmark")
	netDelay := fs.Duration("net-delay", def.NetDelay, "artificial P2P broadcast delay (e.g. 0ms, 15ms)")
	netProfile := fs.String("net-profile", "", "human-readable network condition label")
	quick := fs.Bool("quick", false, "run short smoke configuration")
	verbose := fs.Bool("verbose", false, "stream internal node/consensus logs during benchmark")
	baselinePath := fs.String("baseline", "", "optional baseline JSON path for updated comparison")
	outJSON := fs.String("out-json", "", "optional file path to write JSON benchmark report")
	outMD := fs.String("out-md", "", "optional file path to write Markdown benchmark report")
	timeout := fs.Duration("timeout", 3*time.Minute, "overall benchmark suite timeout")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if !*verbose {
		log.SetOutput(io.Discard)
	}

	seen := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })

	cfg := benchmark.DefaultConfig()
	if *quick {
		cfg = benchmark.QuickConfig()
	}
	if seen["validators"] {
		cfg.Validators = *validators
	}
	if seen["blocks"] {
		cfg.Blocks = *blocks
	}
	if seen["txs"] {
		cfg.TxsPerBlock = *txs
	}
	if seen["accounts"] {
		cfg.SnapshotAccounts = *accounts
	}
	if seen["retain"] {
		cfg.RetainBlocks = *retain
	}
	if seen["net-delay"] {
		cfg.NetDelay = *netDelay
	}
	if seen["net-profile"] {
		cfg.NetProfileLabel = *netProfile
	}

	var baseReport *benchmark.SuiteReport
	if *baselinePath != "" {
		loaded, err := benchmark.LoadJSON(*baselinePath)
		if err != nil {
			return fmt.Errorf("load baseline: %w", err)
		}
		baseReport = loaded
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	report, err := benchmark.RunSuite(ctx, cfg)
	if err != nil {
		return err
	}

	if *outJSON != "" {
		if err := benchmark.SaveJSON(*outJSON, report); err != nil {
			return fmt.Errorf("save JSON: %w", err)
		}
	}
	md := benchmark.FormatMarkdown(report, baseReport)
	if *outMD != "" {
		cleanMD := filepath.Clean(*outMD)
		if dir := filepath.Dir(cleanMD); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return fmt.Errorf("create report dir: %w", err)
			}
		}
		if err := os.WriteFile(cleanMD, []byte(md), 0o600); err != nil {
			return fmt.Errorf("save Markdown: %w", err)
		}
	}

	_, err = fmt.Fprint(out, md)
	return err
}
