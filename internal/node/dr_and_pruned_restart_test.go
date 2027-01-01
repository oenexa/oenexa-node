package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

func seedTestNodeChain(t *testing.T, cfg *config.Config, numBlocks uint64) ([crypto.AddressSize]byte, []byte, []byte) {
	t.Helper()
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address})
	genCfg.Timestamp = time.Now().Add(-time.Hour).UnixNano()
	genesis := genCfg.Build()

	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.Credit(addr, bal)
	}
	st.CommitRoot()

	blocksDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.BlocksDir)
	stateDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.StateDir)
	bdb, err := storage.Open(blocksDir)
	if err != nil {
		t.Fatalf("open blocks db: %v", err)
	}
	defer func() { _ = bdb.Close() }()
	sdb, err := storage.Open(stateDir)
	if err != nil {
		t.Fatalf("open state db: %v", err)
	}
	defer func() { _ = sdb.Close() }()

	bs := storage.NewBlockStore(bdb)
	ss := storage.NewStateStore(sdb)
	if err := bs.PutBlock(genesis); err != nil {
		t.Fatalf("PutBlock genesis: %v", err)
	}
	prev := genesis
	for h := uint64(1); h <= numBlocks; h++ {
		blk := &core.Block{
			Header: core.BlockHeader{
				Version:       core.ProtocolVersion,
				Height:        h,
				PrevHash:      prev.Hash,
				MerkleRoot:    core.EmptyMerkleRoot(),
				Timestamp:     prev.Header.Timestamp + int64(2*time.Second),
				ValidatorAddr: w.Address,
				GasLimit:      core.BlockGasLimit,
				BaseFee:       core.InitialBaseFee,
			},
		}
		if _, err := state.ApplyBlock(st, blk, blk.Header.ValidatorAddr, nil); err != nil {
			t.Fatalf("ApplyBlock %d: %v", h, err)
		}
		blk.Header.StateRoot = st.PreviewRoot()
		blk.Hash = blk.ComputeHash()
		if err := blk.SignHeader(w.PrivateKey); err != nil {
			t.Fatalf("SignHeader %d: %v", h, err)
		}
		if err := bs.PutBlock(blk); err != nil {
			t.Fatalf("PutBlock %d: %v", h, err)
		}
		prev = blk
	}
	if err := bs.UpdateTip(numBlocks, prev.Hash); err != nil {
		t.Fatalf("UpdateTip: %v", err)
	}
	if err := ss.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	return w.Address, w.PublicKey, w.PrivateKey
}

func TestDR_BackupRestoreVerifiesAtomicallyAndEnforcesHWMFloor(t *testing.T) {
	srcCfg := config.Default()
	srcCfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	srcCfg.Node.DataDir = t.TempDir()
	addr, pub, priv := seedTestNodeChain(t, srcCfg, 6)

	srcHWM := resolveDataPath(srcCfg.Node.DataDir, "validator_hwm.json")
	if err := consensus.EnsureHWMFloor(srcHWM, 6); err != nil {
		t.Fatalf("EnsureHWMFloor source: %v", err)
	}

	backupDir := t.TempDir()
	if err := BackupNodeData(srcCfg, backupDir); err != nil {
		t.Fatalf("BackupNodeData: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupDir, "validator_hwm.json.backup")); err != nil {
		t.Fatalf("expected validator_hwm.json.backup alongside DB backups: %v", err)
	}

	dstCfg := config.Default()
	dstCfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	dstCfg.Node.DataDir = t.TempDir()
	if err := RestoreNodeData(backupDir, dstCfg); err != nil {
		t.Fatalf("RestoreNodeData: %v", err)
	}
	if err := VerifyNodeData(dstCfg); err != nil {
		t.Fatalf("VerifyNodeData after restore: %v", err)
	}
	if tipH, err := ReindexNodeData(dstCfg); err != nil || tipH != 6 {
		t.Fatalf("ReindexNodeData after restore: tipH=%d err=%v, want 6", tipH, err)
	}

	// Anti-slashing check: restored host MUST refuse to sign height <= 6!
	dstHWM := resolveDataPath(dstCfg.Node.DataDir, "validator_hwm.json")
	signer, err := consensus.OpenPersistentLocalSigner(addr, pub, priv, dstHWM)
	if err != nil {
		t.Fatalf("OpenPersistentLocalSigner after restore: %v", err)
	}
	if err := signer.SignVote(&consensus.Vote{
		ChainID: core.ChainID, Type: consensus.VotePrevote, Height: 6, Round: 0, Voter: addr, PublicKey: pub,
	}); err == nil {
		t.Fatal("expected restored validator HWM floor to prevent double-signing height <= 6")
	}

	// Corrupt state.backup -> RestoreNodeData MUST fail BEFORE overwriting live blocks DB!
	badBackupDir := t.TempDir()
	blocksRaw, _ := os.ReadFile(filepath.Join(backupDir, "blocks.backup"))
	_ = os.WriteFile(filepath.Join(badBackupDir, "blocks.backup"), blocksRaw, 0o600)
	_ = os.WriteFile(filepath.Join(badBackupDir, "state.backup"), []byte("corrupted-state-payload"), 0o600)
	if err := RestoreNodeData(badBackupDir, dstCfg); err == nil {
		t.Fatal("expected RestoreNodeData to reject corrupted state.backup")
	}
	if err := VerifyNodeData(dstCfg); err != nil {
		t.Fatalf("existing DB corrupted after failed RestoreNodeData: %v", err)
	}
}

func TestPrunedNodeRestart_LoadsChainAbovePrunedHeight(t *testing.T) {
	cfg := config.Default()
	cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg.Node.DataDir = t.TempDir()
	cfg.Node.MinerEnabled = false
	cfg.P2P.ListenAddr = "127.0.0.1:0"
	cfg.RPC.Enabled = false
	cfg.Metrics.Enabled = false
	cfg.Storage.PruningMode = "pruned"
	cfg.Storage.RetainBlocks = 5

	seedTestNodeChain(t, cfg, 12)
	pruned, err := PruneNodeData(cfg, 5)
	if err != nil {
		t.Fatalf("PruneNodeData: %v", err)
	}
	if pruned == 0 {
		t.Fatal("expected PruneNodeData to prune historical blocks")
	}

	n, err := New(cfg, "")
	if err != nil {
		t.Fatalf("node.New on pruned DB failed: %v", err)
	}
	defer n.shutdown()
	if got := n.engine.Height(); got != 13 {
		t.Fatalf("pruned node loaded height = %d, want 13 (tip=12)", got)
	}
}
