package storage

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
)

func buildBenchChain(tb testing.TB, blockCount, accounts int) (*core.Block, []*core.Block, *state.DB) {
	tb.Helper()
	valW, err := crypto.NewWallet()
	if err != nil {
		tb.Fatalf("validator wallet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valW.Address})
	senders := make([]*crypto.Wallet, accounts)
	for i := 0; i < accounts; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			tb.Fatalf("wallet %d: %v", i, err)
		}
		senders[i] = w
		genCfg.Allocations[w.Address] = 1_000 * core.OneONXC
	}
	genesis := genCfg.Build()
	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	_ = st.CommitRoot()

	blocks := make([]*core.Block, blockCount)
	prev := genesis
	for h := 1; h <= blockCount; h++ {
		sender := senders[(h-1)%accounts]
		recv := senders[h%accounts]
		acc := st.GetAccount(sender.Address)
		tx := core.NewTransfer(sender.Address, recv.Address, sender.PublicKey, acc.Nonce, core.OneONXC/10, core.InitialBaseFee)
		if err := tx.Sign(sender.PrivateKey); err != nil {
			tb.Fatalf("Sign: %v", err)
		}
		blk, err := core.NewBlock(
			uint64(h), prev.Hash, st.PreviewRoot(), // #nosec G115 -- h >= 1
			prev.Header.Timestamp+int64(time.Millisecond),
			valW.Address, []*core.Transaction{tx}, core.GasTransfer, core.InitialBaseFee, 0,
		)
		if err != nil {
			tb.Fatalf("NewBlock h=%d: %v", h, err)
		}
		if err := blk.SignHeader(valW.PrivateKey); err != nil {
			tb.Fatalf("SignHeader: %v", err)
		}
		blocks[h-1] = blk
		prev = blk
	}
	return genesis, blocks, st
}

// BenchmarkStorage_ArchiveWriteAndStartup measures LevelDB archival persistence throughput
// and cold startup verification latency (Open + Migrate + LoadState + VerifyChainIntegrity).
func BenchmarkStorage_ArchiveWriteAndStartup(b *testing.B) {
	const blockCount = 20
	genesis, blocks, st := buildBenchChain(b, blockCount, 8)
	b.ReportAllocs()

	var totalStartup time.Duration
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		dir := b.TempDir()
		b.StartTimer()

		bdb, err := Open(filepath.Join(dir, "blocks"))
		if err != nil {
			b.Fatalf("Open blocks: %v", err)
		}
		sdb, err := Open(filepath.Join(dir, "state"))
		if err != nil {
			_ = bdb.Close()
			b.Fatalf("Open state: %v", err)
		}
		bs := NewBlockStore(bdb)
		ss := NewStateStore(sdb)
		if err := bs.Migrate(); err != nil {
			b.Fatalf("Migrate: %v", err)
		}
		if err := bs.PutBlock(genesis); err != nil {
			b.Fatalf("PutBlock genesis: %v", err)
		}
		for _, blk := range blocks {
			rcpt := &TxReceipt{
				TxHash:      blk.Txs[0].Hash,
				BlockHash:   blk.Hash,
				BlockHeight: blk.Header.Height,
				GasUsed:     core.GasTransfer,
				Success:     true,
			}
			if err := bs.PutBlockWithReceipts(blk, []*TxReceipt{rcpt}); err != nil {
				b.Fatalf("PutBlockWithReceipts: %v", err)
			}
			if err := bs.UpdateTip(blk.Header.Height, blk.Hash); err != nil {
				b.Fatalf("UpdateTip: %v", err)
			}
		}
		if err := ss.SaveState(st); err != nil {
			b.Fatalf("SaveState: %v", err)
		}
		_ = bdb.Close()
		_ = sdb.Close()

		tStart := time.Now()
		bdb2, err := Open(filepath.Join(dir, "blocks"))
		if err != nil {
			b.Fatalf("Reopen blocks: %v", err)
		}
		sdb2, err := Open(filepath.Join(dir, "state"))
		if err != nil {
			_ = bdb2.Close()
			b.Fatalf("Reopen state: %v", err)
		}
		bs2 := NewBlockStore(bdb2)
		ss2 := NewStateStore(sdb2)
		if _, err := ss2.LoadState(); err != nil {
			b.Fatalf("LoadState: %v", err)
		}
		if err := bs2.VerifyChainIntegrity(); err != nil {
			b.Fatalf("VerifyChainIntegrity: %v", err)
		}
		totalStartup += time.Since(tStart)
		_ = bdb2.Close()
		_ = sdb2.Close()
	}
	if b.N > 0 {
		b.ReportMetric(totalStartup.Seconds()*1000/float64(b.N), "ms/startup")
	}
}

// BenchmarkStorage_SnapshotExportVerify measures Phase 6 snapshot export and cryptographic verification throughput.
func BenchmarkStorage_SnapshotExportVerify(b *testing.B) {
	const accounts = 100
	valW, err := crypto.NewWallet()
	if err != nil {
		b.Fatalf("wallet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valW.Address})
	st := state.NewStateDB()
	for i := 0; i < accounts; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			b.Fatalf("acct wallet %d: %v", i, err)
		}
		st.SetAccount(w.Address, &state.Account{Balance: core.OneONXC * uint64(i+1), Nonce: uint64(i)}) // #nosec G115 -- loop index >= 0
	}
	root := st.CommitRoot()
	genesis := genCfg.Build()
	blk1, err := core.NewBlock(1, genesis.Hash, root, genesis.Header.Timestamp+1000, valW.Address, nil, 0, core.InitialBaseFee, 0)
	if err != nil {
		b.Fatalf("NewBlock: %v", err)
	}
	if err := blk1.SignHeader(valW.PrivateKey); err != nil {
		b.Fatalf("SignHeader: %v", err)
	}

	dir := b.TempDir()
	bdb, _ := Open(filepath.Join(dir, "blocks"))
	sdb, _ := Open(filepath.Join(dir, "state"))
	defer func() { _ = bdb.Close(); _ = sdb.Close() }()
	bs := NewBlockStore(bdb)
	ss := NewStateStore(sdb)
	_ = bs.Migrate()
	_ = bs.PutBlock(genesis)
	_ = bs.PutBlock(blk1)
	_ = bs.UpdateTip(1, blk1.Hash)
	_ = ss.SaveState(st)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bundle, err := ExportStateSnapshot(bs, ss)
		if err != nil {
			b.Fatalf("ExportStateSnapshot: %v", err)
		}
		if _, err := VerifyStateSnapshotBundle(bundle, func(bl *core.Block) error {
			return bl.VerifyValidatorSig(valW.PublicKey)
		}); err != nil {
			b.Fatalf("VerifyStateSnapshotBundle: %v", err)
		}
	}
	b.StopTimer()
	if secs := b.Elapsed().Seconds(); secs > 0 {
		b.ReportMetric(float64(b.N*accounts)/secs, "accounts/s")
	}
}
