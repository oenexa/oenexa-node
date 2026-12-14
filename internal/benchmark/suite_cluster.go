package benchmark

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

func runExecutionBenchmark(cfg BenchConfig) (ExecutionMetrics, error) {
	batch := cfg.Blocks * cfg.TxsPerBlock
	valW, err := crypto.NewWallet()
	if err != nil {
		return ExecutionMetrics{}, err
	}
	baseSt := state.NewStateDB()
	txs := make([]*core.Transaction, batch)
	for i := 0; i < batch; i++ {
		sw, err := crypto.NewWallet()
		if err != nil {
			return ExecutionMetrics{}, err
		}
		rw, err := crypto.NewWallet()
		if err != nil {
			return ExecutionMetrics{}, err
		}
		baseSt.SetAccount(sw.Address, &state.Account{Balance: 100 * core.OneONXC, Nonce: 0})
		tx := core.NewTransfer(sw.Address, rw.Address, sw.PublicKey, 0, core.OneONXC, core.InitialBaseFee)
		if err := tx.Sign(sw.PrivateKey); err != nil {
			return ExecutionMetrics{}, err
		}
		txs[i] = tx
	}
	blk, err := core.NewBlock(1, [crypto.HashSize]byte{1}, baseSt.CommitRoot(), time.Now().UnixNano(), valW.Address, txs, uint64(batch)*core.GasTransfer, core.InitialBaseFee, 0) // #nosec G115 -- batch > 0
	if err != nil {
		return ExecutionMetrics{}, err
	}

	seqStart := time.Now()
	var seqIters int
	for seqIters = 0; seqIters == 0 || time.Since(seqStart) < 30*time.Millisecond; seqIters++ {
		if _, err := state.ApplyBlock(baseSt.Snapshot(), blk, valW.Address, nil); err != nil {
			return ExecutionMetrics{}, err
		}
	}
	seqDur := time.Since(seqStart)

	parStart := time.Now()
	var parIters int
	for parIters = 0; parIters == 0 || time.Since(parStart) < 30*time.Millisecond; parIters++ {
		if _, err := state.ApplyBlockParallel(baseSt.Snapshot(), blk, valW.Address, nil); err != nil {
			return ExecutionMetrics{}, err
		}
	}
	parDur := time.Since(parStart)

	var seqTPS, parTPS, seqMsPerBlk, parMsPerBlk, speedup float64
	if seqDur.Seconds() > 0 && seqIters > 0 {
		seqTPS = float64(batch*seqIters) / seqDur.Seconds()
		seqMsPerBlk = (seqDur.Seconds() * 1000) / float64(seqIters)
	}
	if parDur.Seconds() > 0 && parIters > 0 {
		parTPS = float64(batch*parIters) / parDur.Seconds()
		parMsPerBlk = (parDur.Seconds() * 1000) / float64(parIters)
	}
	if parTPS > 0 && seqTPS > 0 {
		speedup = parTPS / seqTPS
	}
	return ExecutionMetrics{
		BatchSize:        batch,
		SequentialTPS:    round2(seqTPS),
		SequentialMs:     round2(seqMsPerBlk),
		ParallelTPS:      round2(parTPS),
		ParallelMs:       round2(parMsPerBlk),
		ParallelSpeedupX: round2(speedup),
	}, nil
}

func runClusterBenchmark(ctx context.Context, cfg BenchConfig) (ClusterMetrics, error) {
	rootDir, err := os.MkdirTemp("", "onx-bench-cluster-*")
	if err != nil {
		return ClusterMetrics{}, err
	}
	defer func() { _ = os.RemoveAll(rootDir) }()

	valWallets := make([]*crypto.Wallet, cfg.Validators)
	valAddrs := make([][crypto.AddressSize]byte, cfg.Validators)
	validators := make([]*consensus.Validator, cfg.Validators)
	for i := 0; i < cfg.Validators; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			return ClusterMetrics{}, err
		}
		valWallets[i] = w
		valAddrs[i] = w.Address
		validators[i] = &consensus.Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1}
	}
	vs, err := consensus.NewValidatorSet(validators)
	if err != nil {
		return ClusterMetrics{}, err
	}

	totalTxs := cfg.Blocks * cfg.TxsPerBlock
	senders := make([]*crypto.Wallet, cfg.TxsPerBlock)
	recv, err := crypto.NewWallet()
	if err != nil {
		return ClusterMetrics{}, err
	}
	genCfg := core.DefaultGenesisConfig(valAddrs)
	for i := 0; i < cfg.TxsPerBlock; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			return ClusterMetrics{}, err
		}
		senders[i] = w
		genCfg.Allocations[w.Address] = 10_000 * core.OneONXC
	}
	genesis := genCfg.Build()
	tr := newClusterTracker(cfg.Validators, cfg.NetDelay, cfg.Blocks)

	nodes := make([]*clusterBenchNode, cfg.Validators)
	defer func() {
		for _, cn := range nodes {
			if cn != nil {
				cn.close()
			}
		}
	}()

	for i := 0; i < cfg.Validators; i++ {
		cn, err := startBenchClusterNode(i, filepath.Join(rootDir, fmt.Sprintf("val-%d", i)), valWallets[i], genesis, genCfg.Allocations, vs, tr)
		if err != nil {
			return ClusterMetrics{}, err
		}
		nodes[i] = cn
	}

	connCtx, connCancel := context.WithTimeout(ctx, 15*time.Second)
	defer connCancel()
	for i := 0; i < cfg.Validators; i++ {
		for j := i + 1; j < cfg.Validators; j++ {
			if err := nodes[j].p2pNode.Connect(connCtx, nodes[i].p2pNode.ListenAddrs()[0]); err != nil {
				return ClusterMetrics{}, fmt.Errorf("connect %d->%d: %w", j, i, err)
			}
		}
	}
	if cfg.Validators > 1 {
		time.Sleep(800 * time.Millisecond)
	}

	// Pre-sign deterministic transfer workload before timed cluster loop.
	txBatches := make([][]*core.Transaction, cfg.Blocks)
	var txWireBytesTotal int
	for bIdx := 0; bIdx < cfg.Blocks; bIdx++ {
		txBatches[bIdx] = make([]*core.Transaction, cfg.TxsPerBlock)
		for j := 0; j < cfg.TxsPerBlock; j++ {
			w := senders[j]
			tx := core.NewTransfer(w.Address, recv.Address, w.PublicKey, uint64(bIdx), core.OneONXC/100, core.InitialBaseFee*4) // #nosec G115 -- loop index >= 0
			if err := tx.Sign(w.PrivateKey); err != nil {
				return ClusterMetrics{}, err
			}
			txBatches[bIdx][j] = tx
			txWireBytesTotal += gobEncodedLen(tx)
		}
	}

	finalitySamples := make([]time.Duration, 0, cfg.Blocks)
	txLatSamples := make([]time.Duration, 0, cfg.Blocks)

	resMetrics, runErr := measureResources(func() error {
		for h := 1; h <= cfg.Blocks; h++ {
			height := uint64(h) // #nosec G115 -- h >= 1
			proposer := vs.ProposerForRound(height, 0)
			proposerNode := nodes[0]
			for _, cn := range nodes {
				if cn.wallet.Address == proposer.Address {
					proposerNode = cn
					break
				}
			}

			txSubmitAt := time.Now()
			for _, tx := range txBatches[h-1] {
				if err := proposerNode.pool.Add(tx); err != nil {
					return fmt.Errorf("pool.Add h=%d: %w", height, err)
				}
			}

			tr.mu.Lock()
			tr.propIdxByH[height] = proposerNode.idx
			tr.propStart[height] = time.Now()
			tr.mu.Unlock()

			if err := proposerNode.eng.Step(ctx); err != nil {
				return fmt.Errorf("proposer Step h=%d: %w", height, err)
			}

			waitTimer := time.NewTimer(25 * time.Second)
		waitLoop:
			for {
				select {
				case <-ctx.Done():
					waitTimer.Stop()
					return ctx.Err()
				case <-waitTimer.C:
					return fmt.Errorf("timeout waiting for height %d quorum commit", height)
				case doneH := <-tr.heightDoneCh:
					if doneH == height {
						break waitLoop
					}
				}
			}
			waitTimer.Stop()

			tr.mu.Lock()
			cTime := tr.lastCommitTime[height]
			pStart := tr.propStart[height]
			tr.mu.Unlock()

			finalitySamples = append(finalitySamples, cTime.Sub(pStart))
			txLatSamples = append(txLatSamples, cTime.Sub(txSubmitAt))
		}
		return nil
	})
	if runErr != nil {
		return ClusterMetrics{}, runErr
	}

	// Measure pure state execution across the exact same committed chain outside cluster timing.
	execBase := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		execBase.SetAccount(addr, &state.Account{Balance: bal})
	}
	var pureIters int
	tPure := time.Now()
	for pureIters = 0; pureIters == 0 || time.Since(tPure) < 30*time.Millisecond; pureIters++ {
		iterSt := execBase.Snapshot()
		for h := 1; h <= cfg.Blocks; h++ {
			blk := tr.committedBlks[uint64(h)] // #nosec G115 -- h >= 1
			if blk == nil {
				continue
			}
			if _, err := state.ApplyBlock(iterSt, blk, blk.Header.ValidatorAddr, nil); err != nil {
				return ClusterMetrics{}, err
			}
		}
	}
	pureExecTotal := time.Since(tPure)

	wallSecs := resMetrics.WallDurationMs / 1000
	var pipelineTPS, netMBps float64
	if wallSecs > 0 {
		pipelineTPS = float64(totalTxs) / wallSecs
		tr.mu.Lock()
		fanout := max(cfg.Validators-1, 1)
		totalWireBytes := txWireBytesTotal*fanout + tr.blockWireSum*fanout + tr.voteWireSum*fanout
		tr.mu.Unlock()
		netMBps = float64(totalWireBytes) / (1024 * 1024) / wallSecs
	}

	finStats := computeLatencyStats(finalitySamples)
	purePerBlkMs := (pureExecTotal.Seconds() * 1000) / float64(cfg.Blocks*pureIters)
	overheadMs := finStats.AvgMs - purePerBlkMs
	if overheadMs < 0 {
		overheadMs = 0
	}
	var overheadPct float64
	if finStats.AvgMs > 0 {
		overheadPct = (overheadMs / finStats.AvgMs) * 100
	}

	tr.mu.Lock()
	avgBlkWire, avgVoteWire := 0, 0
	if tr.blockWireCount > 0 {
		avgBlkWire = tr.blockWireSum / tr.blockWireCount
	}
	if tr.voteWireCount > 0 {
		avgVoteWire = tr.voteWireSum / tr.voteWireCount
	}
	propStats := computeLatencyStats(tr.propSamples)
	tr.mu.Unlock()

	return ClusterMetrics{
		Validators:           cfg.Validators,
		CommittedBlocks:      cfg.Blocks,
		CommittedTxs:         totalTxs,
		PipelineTPS:          round2(pipelineTPS),
		TxLatency:            computeLatencyStats(txLatSamples),
		FinalityLatency:      finStats,
		BlockPropagation:     propStats,
		PureExecMsPerBlock:   round3(purePerBlkMs),
		ConsensusOverheadMs:  round2(overheadMs),
		ConsensusOverheadPct: round2(overheadPct),
		BlockWireBytesAvg:    avgBlkWire,
		TxWireBytesAvg:       txWireBytesTotal / totalTxs,
		VoteWireBytesAvg:     avgVoteWire,
		ClusterNetworkMBps:   round2(netMBps),
		Resources:            resMetrics,
	}, nil
}
