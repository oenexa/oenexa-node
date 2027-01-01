package node

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
)

func TestPhase4_NodePersistsSlashesAndDelegationsAcrossRestart(t *testing.T) {
	dataDir := t.TempDir()
	pw := "phase4-strong-test-pass"

	wVal, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	wPeer, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}

	ksFile := resolveDataPath(dataDir, "keystore.json")
	if err := keystore.Encrypt(ksFile, pw, wVal); err != nil {
		t.Fatal(err)
	}

	makeCfg := func() *config.Config {
		cfg := config.Default()
		cfg.Chain.NetworkID = 3 // isolated fixture, no mainnet ceremony
		cfg.Node.DataDir = dataDir
		cfg.Node.KeystoreFile = "keystore.json"
		cfg.Node.MinerEnabled = false
		cfg.P2P.ListenAddr = "127.0.0.1:0"
		cfg.RPC.Enabled = true
		cfg.RPC.ListenAddr = "127.0.0.1:0"
		cfg.Metrics.Enabled = false
		cfg.Upgrade.Disabled = true
		cfg.Chain.Validators = []string{
			crypto.ToHex(wVal.Address),
			crypto.ToHex(wPeer.Address),
		}
		cfg.Chain.ValidatorPublicKeys = map[string]string{
			crypto.ToHex(wVal.Address):  hex.EncodeToString(wVal.PublicKey),
			crypto.ToHex(wPeer.Address): hex.EncodeToString(wPeer.PublicKey),
		}
		return cfg
	}

	// Boot Node 1, stake to wVal, trigger equivocation against wPeer, commit block 1, then shut down.
	n1, err := New(makeCfg(), pw)
	if err != nil {
		t.Fatalf("New(n1): %v", err)
	}
	defer n1.shutdown()
	if n1.delegationMgr == nil {
		t.Fatal("expected Node.delegationMgr to be initialized")
	}

	stakeTx := &core.Transaction{
		Version:   1,
		ChainID:   chainIDOrDefault(uint64(n1.cfg.Chain.NetworkID)),
		Type:      core.TxStake,
		From:      wVal.Address,
		To:        wVal.Address,
		Amount:    2_000 * core.OneONXC,
		GasLimit:  core.GasStake,
		GasPrice:  core.InitialBaseFee * 2,
		Timestamp: time.Now().UnixNano(),
		PublicKey: wVal.PublicKey,
	}
	if err := stakeTx.Sign(wVal.PrivateKey); err != nil {
		t.Fatal(err)
	}
	if err := n1.pool.Add(stakeTx); err != nil {
		t.Fatalf("pool.Add TxStake: %v", err)
	}

	vA := &consensus.Vote{ChainID: stakeTx.ChainID, Type: consensus.VotePrevote, Height: 1, Round: 0, BlockHash: crypto.Hash256([]byte("blkA")), Voter: wPeer.Address, PublicKey: wPeer.PublicKey}
	vB := &consensus.Vote{ChainID: stakeTx.ChainID, Type: consensus.VotePrevote, Height: 1, Round: 0, BlockHash: crypto.Hash256([]byte("blkB")), Voter: wPeer.Address, PublicKey: wPeer.PublicKey}
	_ = vA.Sign(wPeer.PrivateKey)
	_ = vB.Sign(wPeer.PrivateKey)
	_ = n1.engine.AcceptVote(vA)
	_ = n1.engine.AcceptVote(vB)

	time.Sleep(2 * time.Millisecond)
	blk1, snap1, results1, err := n1.engine.BuildBlockWithResults(1)
	if err != nil {
		t.Fatalf("BuildBlockWithResults: %v", err)
	}
	if err := n1.engine.CommitWithResults(blk1, snap1, results1); err != nil {
		t.Fatalf("CommitWithResults: %v", err)
	}
	if n1.delegationMgr.TotalDelegatedStake() != 2_000*core.OneONXC {
		t.Fatalf("n1 TotalDelegatedStake: want %d, got %d", 2_000*core.OneONXC, n1.delegationMgr.TotalDelegatedStake())
	}
	n1.shutdown()

	// Reboot Node 2 on same DataDir and verify slashed wPeer power + delegation state survive restart.
	n2, err := New(makeCfg(), pw)
	if err != nil {
		t.Fatalf("New(n2): %v", err)
	}
	defer n2.shutdown()

	if got := n2.delegationMgr.TotalDelegatedStake(); got != 2_000*core.OneONXC {
		t.Fatalf("restarted TotalDelegatedStake: want %d, got %d", 2_000*core.OneONXC, got)
	}
	if got := n2.delegationMgr.LastAppliedHeight(); got != 1 {
		t.Fatalf("restarted LastAppliedHeight: want 1, got %d", got)
	}
	if dels := n2.delegationMgr.GetDelegations(wVal.Address); len(dels) != 1 || dels[0].Amount != 2_000*core.OneONXC {
		t.Fatalf("restarted GetDelegations mismatch: %+v", dels)
	}

	// Verify jailed peer validator stayed at 0 voting power across restart.
	vs2 := n2.engine.ValidatorSet()
	if peerVal := vs2.Get(wPeer.Address); peerVal == nil || peerVal.VotingPower != 0 {
		t.Fatalf("restarted jailed validator wPeer must have 0 voting power, got %+v", peerVal)
	}
	if got := vs2.SlashCount(wPeer.Address); got != 1 {
		t.Fatalf("restarted wPeer SlashCount: want 1, got %d", got)
	}
	peerBlk := n2.engine.BlockByHeight(1)
	if peerBlk == nil || len(peerBlk.Evidence) != 1 {
		t.Fatalf("expected block 1 evidence to persist across restart")
	}

	// Verify RPC is wired with live DelegationManager after restart.
	body := `{"jsonrpc":"2.0","id":1,"method":"onxc_getTotalDelegated","params":[]}`
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	n2.rpcServer.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("RPC HTTP status: want 200, got %d", rr.Code)
	}
	var rpcResp struct {
		Result struct {
			TotalDelegated uint64 `json:"total_delegated"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("decode RPC response: %v (%s)", err, rr.Body.String())
	}
	if rpcResp.Result.TotalDelegated != 2_000*core.OneONXC {
		t.Fatalf("RPC onxc_getTotalDelegated after restart: want %d, got %d", 2_000*core.OneONXC, rpcResp.Result.TotalDelegated)
	}
}
