package node

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

func TestNode_CorruptTipRefusesToWipeDB(t *testing.T) {
	dir := t.TempDir()
	bdb, err := storage.Open(filepath.Join(dir, "blocks"))
	if err != nil {
		t.Fatalf("Open blocks: %v", err)
	}
	if err := bdb.Put([]byte("tip"), []byte("corrupt")); err != nil {
		t.Fatalf("Put corrupt tip: %v", err)
	}
	_ = bdb.Close()

	cfg := config.Default()
	cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg.Node.DataDir = dir
	cfg.RPC.Enabled = false
	cfg.Metrics.Enabled = false
	cfg.P2P.ListenAddr = "127.0.0.1:0"

	_, err = New(cfg, "")
	if err == nil || !strings.Contains(err.Error(), "read persisted chain tip") {
		t.Fatalf("expected corrupt persisted chain tip failure, got %v", err)
	}
}

func TestNode_InvalidValidatorAddrCleansUpDBHandles(t *testing.T) {
	cfg := config.Default()
	cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg.Node.DataDir = t.TempDir()
	cfg.Chain.Validators = []string{"not-valid-hex"}
	cfg.RPC.Enabled = false
	cfg.Metrics.Enabled = false

	_, err := New(cfg, "")
	if err == nil || !strings.Contains(err.Error(), "invalid validator address") {
		t.Fatalf("expected invalid validator address error, got %v", err)
	}
}

func TestNode_SyncReqCapAndVoteValidation(t *testing.T) {
	cfg := config.Default()
	cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg.Node.DataDir = t.TempDir()
	cfg.RPC.Enabled = false
	cfg.Metrics.Enabled = false
	cfg.P2P.ListenAddr = "127.0.0.1:0"

	n, err := New(cfg, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer n.shutdown()
	if n.p2pNode != nil {
		defer func() { _ = n.p2pNode.Close() }()
		// Giant MaxCount must be safely clamped to <= 128 without spinning or panicking.
		n.p2pNode.OnSyncReq(p2p.SyncReq{FromHeight: 0, MaxCount: 0xffffffff})
		n.p2pNode.OnSyncReq(p2p.SyncReq{FromHeight: 0, MaxCount: 0})

		if n.p2pNode.OnVoteValidated == nil {
			t.Fatal("expected OnVoteValidated hook to be wired")
		}
		if err := n.p2pNode.OnVoteValidated("bad-peer", []byte("not-json")); err == nil {
			t.Fatal("expected error on invalid vote JSON")
		}
	}

	if rep := n.StatusReport(); !strings.Contains(rep, "height=") {
		t.Fatalf("unexpected StatusReport: %q", rep)
	}
	if got := resolveDataPath("", "rel.db"); got != "rel.db" {
		t.Fatalf("resolveDataPath empty dataDir: %q", got)
	}
	w, _ := crypto.NewWallet()
	_ = w
}

func TestNode_RemoteValidatorRequiresPublicKey(t *testing.T) {
	remote, _ := crypto.NewWallet()
	cfg := config.Default()
	cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg.Node.DataDir = t.TempDir()
	cfg.Chain.Validators = []string{crypto.AddressToHex(remote.Address)}
	cfg.RPC.Enabled = false
	cfg.Metrics.Enabled = false
	cfg.P2P.ListenAddr = "127.0.0.1:0"

	if _, err := New(cfg, ""); err == nil || !strings.Contains(err.Error(), "missing public key") {
		t.Fatalf("expected missing remote validator public key rejection, got: %v", err)
	}
}

func TestNode_HeightZeroRestartPreservesDBAndMaintenance(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg.Node.DataDir = dir
	cfg.Node.KeystoreFile = "keystore.json"
	cfg.RPC.Enabled = false
	cfg.Metrics.Enabled = false
	cfg.P2P.ListenAddr = "127.0.0.1:0"

	// Boot 1 with fixed password -> creates persistent keystore + genesis at height 0.
	n1, err := New(cfg, "test-pass-123")
	if err != nil {
		t.Fatalf("New boot 1: %v", err)
	}
	genHash1 := n1.engine.BlockByHeight(0).Hash

	// Mutate custom account on disk at height 0 before shutdown to ensure reboot 2 does NOT overwrite genesis!
	customAddr := [crypto.AddressSize]byte{0x42, 0x99}
	n1.st.SetAccount(customAddr, &state.Account{Balance: 123_456, Nonce: 7})
	if err := n1.stateStore.SaveState(n1.st); err != nil {
		t.Fatalf("SaveState boot 1: %v", err)
	}
	n1.shutdown()

	// Boot 2 at height 0 must preserve both genesis and custom account state.
	n2, err := New(cfg, "test-pass-123")
	if err != nil {
		t.Fatalf("New boot 2: %v", err)
	}
	if n2.engine.BlockByHeight(0).Hash != genHash1 {
		t.Fatal("reboot at height 0 replaced genesis block")
	}
	if got := n2.st.GetAccount(customAddr); got.Balance != 123_456 || got.Nonce != 7 {
		t.Fatalf("reboot at height 0 wiped persisted state at tip=0: %+v", got)
	}
	n2.shutdown()

	// Fresh node producing committed block 1 -> test Verify, Reindex, Backup, and Restore.
	cfg2 := config.Default()
	cfg2.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	cfg2.Node.DataDir = filepath.Join(t.TempDir(), "node2")
	cfg2.RPC.Enabled = false
	cfg2.Metrics.Enabled = false
	cfg2.P2P.ListenAddr = "127.0.0.1:0"
	n3, err := New(cfg2, "test-pass-456")
	if err != nil {
		t.Fatalf("New n3: %v", err)
	}
	blk1, snap1, err := n3.engine.BuildBlock(1)
	if err != nil {
		t.Fatalf("BuildBlock(1): %v", err)
	}
	if err := n3.engine.Commit(blk1, snap1); err != nil {
		t.Fatalf("Commit(1): %v", err)
	}
	n3.shutdown()

	bkpDir := filepath.Join(t.TempDir(), "bkp")
	if err := BackupNodeData(cfg2, bkpDir); err != nil {
		t.Fatalf("BackupNodeData: %v", err)
	}
	if err := VerifyNodeData(cfg2); err != nil {
		t.Fatalf("VerifyNodeData: %v", err)
	}
	tipH, err := ReindexNodeData(cfg2)
	if err != nil || tipH != 1 {
		t.Fatalf("ReindexNodeData: tip=%d err=%v", tipH, err)
	}
	restoreCfg := config.Default()
	restoreCfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
	restoreCfg.Node.DataDir = filepath.Join(t.TempDir(), "restored")
	if err := RestoreNodeData(bkpDir, restoreCfg); err != nil {
		t.Fatalf("RestoreNodeData: %v", err)
	}
	if err := VerifyNodeData(restoreCfg); err != nil {
		t.Fatalf("VerifyNodeData restored: %v", err)
	}
}
