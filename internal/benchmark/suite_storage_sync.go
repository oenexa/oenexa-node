package benchmark

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/node"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
	chainsync "github.com/oenexa/oenexa/internal/sync"
)

func runStorageAndSyncBenchmarks(ctx context.Context, cfg BenchConfig) (SyncMetrics, StorageMetrics, error) {
	rootDir, err := os.MkdirTemp("", "onx-bench-sync-*")
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	defer func() { _ = os.RemoveAll(rootDir) }()

	valW, err := crypto.NewWallet()
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: valW.Address, PublicKey: valW.PublicKey, VotingPower: 1},
	})
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}

	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valW.Address})
	acctCount := cfg.SnapshotAccounts
	if acctCount < cfg.TxsPerBlock {
		acctCount = cfg.TxsPerBlock
	}
	wallets := make([]*crypto.Wallet, acctCount)
	for i := 0; i < acctCount; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			return SyncMetrics{}, StorageMetrics{}, err
		}
		wallets[i] = w
		genCfg.Allocations[w.Address] = 5_000 * core.OneONXC
	}
	genesis := genCfg.Build()

	prodDir := filepath.Join(rootDir, "producer")
	bdb, err := storage.Open(filepath.Join(prodDir, "blocks"))
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	sdb, err := storage.Open(filepath.Join(prodDir, "state"))
	if err != nil {
		_ = bdb.Close()
		return SyncMetrics{}, StorageMetrics{}, err
	}
	bs := storage.NewBlockStore(bdb)
	ss := storage.NewStateStore(sdb)
	if err := bs.Migrate(); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return SyncMetrics{}, StorageMetrics{}, err
	}
	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	if err := bs.PutBlock(genesis); err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	if err := ss.SaveState(st); err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	if err := bs.UpdateTip(0, genesis.Hash); err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	st, err = ss.LoadState()
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}

	pool := mempool.New(10_000)
	eng := consensus.NewEngine(valW.Address, valW.PublicKey, valW.PrivateKey, vs, st, pool, genesis, nil, nil)
	eng.SetBlockLoaders(bs.GetBlockByHeight, bs.GetBlock)

	var diskWriteDur time.Duration
	for h := 1; h <= cfg.Blocks; h++ {
		for j := 0; j < cfg.TxsPerBlock; j++ {
			sw := wallets[j%len(wallets)]
			rw := wallets[(j+1)%len(wallets)]
			nonce := uint64(h - 1) // #nosec G115 -- h >= 1
			tx := core.NewTransfer(sw.Address, rw.Address, sw.PublicKey, nonce, core.OneONXC/100, core.InitialBaseFee*4)
			if err := tx.Sign(sw.PrivateKey); err != nil {
				return SyncMetrics{}, StorageMetrics{}, err
			}
			if err := pool.Add(tx); err != nil {
				return SyncMetrics{}, StorageMetrics{}, err
			}
		}
		blk, snap, results, err := eng.BuildBlockWithResults(uint64(h)) // #nosec G115 -- h >= 1
		if err != nil {
			return SyncMetrics{}, StorageMetrics{}, err
		}
		eng.OnBlockCommitted = func(b *core.Block, res []*state.TxResult) error {
			t0 := time.Now()
			if err := bs.PutBlockWithReceipts(b, node.BuildReceipts(b, res)); err != nil {
				return err
			}
			if err := ss.SaveState(st); err != nil {
				return err
			}
			err := bs.UpdateTip(b.Header.Height, b.Hash)
			diskWriteDur += time.Since(t0)
			return err
		}
		if err := eng.CommitWithResults(blk, snap, results); err != nil {
			return SyncMetrics{}, StorageMetrics{}, err
		}
	}

	// Start producer libp2p node with block-sync and snapshot-sync responders.
	prodP2P, err := p2p.NewNode(p2p.NewIdentity(valW.PublicKey, valW.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	prodCtx, prodCancel := context.WithCancel(ctx)
	defer func() {
		prodCancel()
		_ = prodP2P.Close()
	}()
	prodP2P.SetSyncResponder(func(req p2p.SyncReq) p2p.SyncRes {
		maxCnt := req.MaxCount
		if maxCnt == 0 || maxCnt > 128 {
			maxCnt = 128
		}
		var blks []*core.Block
		for i := uint32(0); i < maxCnt; i++ {
			b, gErr := bs.GetBlockByHeight(req.FromHeight + uint64(i))
			if gErr != nil || b == nil {
				break
			}
			blks = append(blks, b)
		}
		return p2p.SyncRes{Blocks: blks}
	})
	prodP2P.SetSnapshotResponder(func() ([]byte, error) {
		bundle, eErr := storage.ExportStateSnapshot(bs, ss)
		if eErr != nil {
			return nil, eErr
		}
		return json.Marshal(bundle)
	})
	if err := prodP2P.Start(prodCtx); err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}

	blockSyncMs, err := benchObserverBlockSync(prodCtx, filepath.Join(rootDir, "obs-blocks"), prodP2P.ListenAddrs()[0], prodP2P.Host().ID(), genesis, genCfg.Allocations, vs, uint64(cfg.Blocks)) // #nosec G115 -- Blocks > 0
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	snapBytes, snapSyncMs, err := benchObserverSnapshotSync(prodCtx, filepath.Join(rootDir, "obs-snap"), prodP2P.ListenAddrs()[0], prodP2P.Host().ID(), genesis, genCfg.Allocations, vs, uint64(cfg.Blocks)) // #nosec G115 -- Blocks > 0
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}

	prodCancel()
	_ = prodP2P.Close()
	_ = bdb.Close()
	_ = sdb.Close()

	// Measure archive disk size, pruning + compaction savings, and cold startup.
	archiveBytes, err := dirSizeBytes(prodDir)
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	var diskMBps float64
	if diskWriteDur.Seconds() > 0 {
		diskMBps = float64(archiveBytes) / (1024 * 1024) / diskWriteDur.Seconds()
	}

	bdbP, err := storage.Open(filepath.Join(prodDir, "blocks"))
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	bsP := storage.NewBlockStore(bdbP)
	prunedRemoved, err := bsP.PruneOldBlocks(cfg.RetainBlocks)
	if err != nil {
		_ = bdbP.Close()
		return SyncMetrics{}, StorageMetrics{}, err
	}
	_ = bdbP.Compact()
	_ = bdbP.Close()

	prunedBytes, err := dirSizeBytes(prodDir)
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	var savedPct float64
	if archiveBytes > 0 && archiveBytes >= prunedBytes {
		savedPct = float64(archiveBytes-prunedBytes) / float64(archiveBytes) * 100
	}

	// Measure cold node startup recovery (Open + Migrate check + LoadState + VerifyChainIntegrity).
	tStart := time.Now()
	bdbR, err := storage.Open(filepath.Join(prodDir, "blocks"))
	if err != nil {
		return SyncMetrics{}, StorageMetrics{}, err
	}
	sdbR, err := storage.Open(filepath.Join(prodDir, "state"))
	if err != nil {
		_ = bdbR.Close()
		return SyncMetrics{}, StorageMetrics{}, err
	}
	bsR := storage.NewBlockStore(bdbR)
	ssR := storage.NewStateStore(sdbR)
	if _, err := ssR.LoadState(); err != nil {
		_ = bdbR.Close()
		_ = sdbR.Close()
		return SyncMetrics{}, StorageMetrics{}, err
	}
	if err := bsR.VerifyChainIntegrity(); err != nil {
		_ = bdbR.Close()
		_ = sdbR.Close()
		return SyncMetrics{}, StorageMetrics{}, err
	}
	startupMs := time.Since(tStart).Seconds() * 1000
	_ = bdbR.Close()
	_ = sdbR.Close()

	var blkSyncRate, snapAcctsSec, speedup float64
	if blockSyncMs > 0 {
		blkSyncRate = float64(cfg.Blocks) / (blockSyncMs / 1000)
	}
	if snapSyncMs > 0 {
		snapAcctsSec = float64(len(genCfg.Allocations)) / (snapSyncMs / 1000)
		speedup = blockSyncMs / snapSyncMs
	}

	return SyncMetrics{
		BlockSyncBlocks:       cfg.Blocks,
		BlockSyncMs:           round2(blockSyncMs),
		BlockSyncBlocksPerSec: round2(blkSyncRate),
		SnapshotAccounts:      len(genCfg.Allocations),
		SnapshotBundleBytes:   snapBytes,
		SnapshotSyncMs:        round2(snapSyncMs),
		SnapshotAcctsPerSec:   round2(snapAcctsSec),
		SpeedupFactorX:        round2(speedup),
	}, StorageMetrics{
		BlocksWritten:        cfg.Blocks,
		DiskWriteMBps:        round2(diskMBps),
		ArchiveTotalBytes:    archiveBytes,
		ArchiveBytesPerBlock: round2(float64(archiveBytes) / float64(cfg.Blocks)),
		PrunedBlocksRemoved:  prunedRemoved,
		PrunedTotalBytes:     prunedBytes,
		SpaceSavedPct:        round2(savedPct),
		ColdStartupMs:        round2(startupMs),
	}, nil
}

func setupObserverNode(ctx context.Context, dir string, genesis *core.Block, allocs map[[crypto.AddressSize]byte]uint64, vs *consensus.ValidatorSet) (*storage.DB, *storage.DB, *consensus.Engine, *p2p.Node, *chainsync.Syncer, error) {
	ow, err := crypto.NewWallet()
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	bdb, err := storage.Open(filepath.Join(dir, "blocks"))
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	sdb, err := storage.Open(filepath.Join(dir, "state"))
	if err != nil {
		_ = bdb.Close()
		return nil, nil, nil, nil, nil, err
	}
	bs := storage.NewBlockStore(bdb)
	ss := storage.NewStateStore(sdb)
	if err := bs.Migrate(); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, nil, nil, nil, nil, err
	}
	st := state.NewStateDB()
	for addr, bal := range allocs {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	if err := bs.PutBlock(genesis); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, nil, nil, nil, nil, err
	}
	if err := ss.SaveState(st); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, nil, nil, nil, nil, err
	}
	if err := bs.UpdateTip(0, genesis.Hash); err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, nil, nil, nil, nil, err
	}
	st, err = ss.LoadState()
	if err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, nil, nil, nil, nil, err
	}
	eng := consensus.NewEngine(ow.Address, ow.PublicKey, ow.PrivateKey, vs, st, mempool.New(1024), genesis, nil, nil)
	eng.SetBlockLoaders(bs.GetBlockByHeight, bs.GetBlock)
	p2pN, err := p2p.NewNode(p2p.NewIdentity(ow.PublicKey, ow.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, nil, nil, nil, nil, err
	}
	syncer := chainsync.New(eng, st, bs, p2pN, nil, nil)
	syncer.SetValidatorSet(vs)
	syncer.SetStateStore(ss)
	if err := p2pN.Start(ctx); err != nil {
		_ = p2pN.Close()
		_ = bdb.Close()
		_ = sdb.Close()
		return nil, nil, nil, nil, nil, err
	}
	return bdb, sdb, eng, p2pN, syncer, nil
}
