package test_test

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/node"
	"github.com/oenexa/oenexa/internal/rpc"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

// TestRealScenario_FullBlockchainLifecycle tests a complete real-world scenario:
// 1. Initialize validator, Alice, Bob, and Charlie wallets with ML-DSA-65 post-quantum cryptography.
// 2. Genesis state creation with transparent fund allocations.
// 3. Mempool initialization with capacity and priority queues.
// 4. BFT consensus engine creation with active validator set.
// 5. JSON-RPC server exposure for Web3/Oenexa API endpoints.
// 6. Alice signs and broadcasts a transfer to Bob via JSON-RPC.
// 7. Validator produces and commits block 1.
// 8. Bob receives transparent funds, sender pays base fee + tip.
// 9. Alice deposits transparent ONXC into the shielded privacy pool (Shield transaction).
// 10. Validator produces and commits block 2.
// 11. Turnstile invariant verified: Transparent Supply + Shielded Supply == Total Supply.
// 12. Complete Web3 and Oenexa JSON-RPC methods queried and validated.
func TestRealScenario_FullBlockchainLifecycle(t *testing.T) {
	// ── 1. Create Wallets ──────────────────────────────────────────────────
	valWallet, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("failed to create validator wallet: %v", err)
	}
	aliceWallet, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("failed to create Alice wallet: %v", err)
	}
	bobWallet, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("failed to create Bob wallet: %v", err)
	}

	// ── 2. Genesis State Setup ─────────────────────────────────────────────
	st := state.NewStateDB()
	st.SetShieldedVerifier(func(_ *state.DB, _ *core.Transaction) error { return nil })
	initialAliceBal := 5_000 * core.OneONXC
	st.SetAccount(aliceWallet.Address, &state.Account{
		Balance: initialAliceBal,
		Nonce:   0,
	})
	st.SetAccount(valWallet.Address, &state.Account{
		Balance: 1_000 * core.OneONXC,
		Nonce:   0,
	})

	genesisRoot := st.CommitRoot()
	genesisBlk, err := core.NewBlock(
		0,
		crypto.ZeroHash,
		genesisRoot,
		time.Now().UnixNano(),
		valWallet.Address,
		nil,
		0,
		core.InitialBaseFee,
		0,
	)
	if err != nil {
		t.Fatalf("failed to create genesis block: %v", err)
	}

	db, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("failed to open block store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	bs := storage.NewBlockStore(db)
	if err := bs.PutBlock(genesisBlk); err != nil {
		t.Fatalf("failed to persist genesis block: %v", err)
	}
	if err := bs.UpdateTip(0, genesisBlk.Hash); err != nil {
		t.Fatalf("failed to initialize chain tip: %v", err)
	}

	// ── 3. Validator Set & Consensus Engine ────────────────────────────────
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{
			Address:     valWallet.Address,
			PublicKey:   valWallet.PublicKey,
			VotingPower: 100,
		},
	})
	if err != nil {
		t.Fatalf("failed to create validator set: %v", err)
	}

	pool := mempool.New(10_000)
	engine := consensus.NewEngine(
		valWallet.Address,
		valWallet.PublicKey,
		valWallet.PrivateKey,
		vs,
		st,
		pool,
		genesisBlk,
		nil,
		nil,
	)
	engine.OnBlockCommitted = func(blk *core.Block, results []*state.TxResult) error {
		if err := bs.PutBlockWithReceipts(blk, node.BuildReceipts(blk, results)); err != nil {
			return err
		}
		return bs.UpdateTip(blk.Header.Height, blk.Hash)
	}

	// ── 4. Setup RPC Server ────────────────────────────────────────────────
	api := rpc.NewAPI(engine, st, pool, nil, func() int { return 3 }, "1.0.0")
	api.SetBlockStore(bs)
	server := rpc.NewServer("127.0.0.1:0", api, 5*time.Second, 5*time.Second)
	ts := httptest.NewServer(server)
	defer ts.Close()

	// ── 5. Verify Initial RPC Queries ──────────────────────────────────────
	// Test eth_chainId
	chainIDRes := callRPC(t, ts.URL, "eth_chainId", nil)
	if chainIDRes != fmt.Sprintf("0x%x", core.ChainID) {
		t.Errorf("eth_chainId: want 0x%x, got %v", core.ChainID, chainIDRes)
	}

	// Test net_version
	netVerRes := callRPC(t, ts.URL, "net_version", nil)
	if netVerRes != strconv.Itoa(core.ChainID) {
		t.Errorf("net_version: want %d, got %v", core.ChainID, netVerRes)
	}

	// Test web3_clientVersion
	clientVer := callRPC(t, ts.URL, "web3_clientVersion", nil)
	if clientVer != "Oenexa/v1.0.0" {
		t.Errorf("web3_clientVersion: want Oenexa/v1.0.0, got %v", clientVer)
	}

	// Test onxc_chainInfo
	chainInfoRaw := callRPC(t, ts.URL, "onxc_chainInfo", nil)
	var chainInfo rpc.ChainInfo
	reencodeJSON(chainInfoRaw, &chainInfo)
	if chainInfo.Height != 1 { // Genesis block is height 0, engine length is 1
		t.Errorf("chainInfo.Height: want 1, got %d", chainInfo.Height)
	}
	if chainInfo.PeerCount != 3 {
		t.Errorf("chainInfo.PeerCount: want 3, got %d", chainInfo.PeerCount)
	}

	// Query Alice balance via eth_getBalance
	aliceBalRes := callRPC(t, ts.URL, "eth_getBalance", []string{crypto.AddressToHex(aliceWallet.Address)})
	var balMap map[string]interface{}
	reencodeJSON(aliceBalRes, &balMap)
	if uint64(balMap["balance"].(float64)) != initialAliceBal {
		t.Errorf("Alice balance mismatch: want %d, got %v", initialAliceBal, balMap["balance"])
	}

	// ── 6. Create, Sign & Send Alice -> Bob Transfer ───────────────────────
	transferAmount := 250 * core.OneONXC
	gasPrice := core.InitialBaseFee + 5 // base fee + priority tip
	tx1 := core.NewTransfer(
		aliceWallet.Address,
		bobWallet.Address,
		aliceWallet.PublicKey,
		0,
		transferAmount,
		gasPrice,
	)
	if err := tx1.Sign(aliceWallet.PrivateKey); err != nil {
		t.Fatalf("failed to sign tx: %v", err)
	}

	tx1Bytes, err := rpc.GobEncodeTx(tx1)
	if err != nil {
		t.Fatalf("failed to gob-encode tx: %v", err)
	}
	tx1Hex := hex.EncodeToString(tx1Bytes)

	// Broadcast via eth_sendRawTransaction
	sendRes := callRPC(t, ts.URL, "eth_sendRawTransaction", []string{tx1Hex})
	var sendMap map[string]string
	reencodeJSON(sendRes, &sendMap)
	if sendMap["tx_hash"] != crypto.ToHex(tx1.Hash) {
		t.Errorf("tx_hash mismatch: want %s, got %s", crypto.ToHex(tx1.Hash), sendMap["tx_hash"])
	}

	// Mempool should have 1 pending transaction
	if pool.Len() != 1 {
		t.Fatalf("expected 1 tx in mempool, got %d", pool.Len())
	}

	// ── 7. Produce and Commit Block 1 ──────────────────────────────────────
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Propose block
	proposalBlk, pState, results, err := engine.BuildBlockWithResults(1)
	if err != nil {
		t.Fatalf("failed to build block 1: %v", err)
	}
	if len(proposalBlk.Txs) != 1 {
		t.Fatalf("expected 1 tx in block 1, got %d", len(proposalBlk.Txs))
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 execution result in block 1, got %d", len(results))
	}

	// Commit block 1
	if err := engine.CommitWithResults(proposalBlk, pState, results); err != nil {
		t.Fatalf("failed to commit block 1: %v", err)
	}

	// Mempool should now be purged
	if pool.Len() != 0 {
		t.Errorf("mempool not purged after commit, len=%d", pool.Len())
	}

	// ── 8. Verify Balances and Receipts ────────────────────────────────────
	bobBalRes := callRPC(t, ts.URL, "onxc_getBalance", []string{crypto.AddressToHex(bobWallet.Address)})
	reencodeJSON(bobBalRes, &balMap)
	if uint64(balMap["balance"].(float64)) != transferAmount {
		t.Errorf("Bob balance: want %d, got %v", transferAmount, balMap["balance"])
	}

	// Verify Alice balance deducted transfer amount + gas used
	aliceBalRes = callRPC(t, ts.URL, "eth_getBalance", []string{crypto.AddressToHex(aliceWallet.Address)})
	reencodeJSON(aliceBalRes, &balMap)
	gasCost := core.GasTransfer * gasPrice
	expectedAliceBal := initialAliceBal - transferAmount - gasCost
	if uint64(balMap["balance"].(float64)) != expectedAliceBal {
		t.Errorf("Alice balance: want %d, got %v", expectedAliceBal, balMap["balance"])
	}

	// Query transaction receipt
	receiptRes := callRPC(t, ts.URL, "eth_getTransactionReceipt", []string{"0x" + crypto.ToHex(tx1.Hash)})
	var receipt rpc.TxReceipt
	reencodeJSON(receiptRes, &receipt)
	if receipt.Status != "0x1" {
		t.Errorf("receipt.Status: want 0x1, got %s", receipt.Status)
	}
	if receipt.BlockNumber != "0x1" {
		t.Errorf("receipt.BlockNumber: want 0x1, got %s", receipt.BlockNumber)
	}

	// Query transaction by hash
	txByHashRes := callRPC(t, ts.URL, "eth_getTransactionByHash", []string{"0x" + crypto.ToHex(tx1.Hash)})
	var txInfo rpc.TxInfo
	reencodeJSON(txByHashRes, &txInfo)
	if txInfo.Amount != transferAmount {
		t.Errorf("txInfo.Amount: want %d, got %d", transferAmount, txInfo.Amount)
	}

	// Query block 1 by number
	blkByNumRes := callRPC(t, ts.URL, "eth_getBlockByNumber", []interface{}{1})
	var blkInfo rpc.BlockInfo
	reencodeJSON(blkByNumRes, &blkInfo)
	if blkInfo.Height != 1 {
		t.Errorf("blkInfo.Height: want 1, got %d", blkInfo.Height)
	}
	if blkInfo.TxCount != 1 {
		t.Errorf("blkInfo.TxCount: want 1, got %d", blkInfo.TxCount)
	}

	// ── 9. Shield Operation: Alice Deposits to Shielded Pool ───────────────
	shieldAmount := 100 * core.OneONXC
	var noteCommitment [32]byte
	h := crypto.Hash256([]byte("alice_private_shielded_note_data"))
	copy(noteCommitment[:], h[:])

	txShield := core.NewShield(
		aliceWallet.Address,
		aliceWallet.PublicKey,
		1, // Alice's next nonce
		shieldAmount,
		core.InitialBaseFee,
		noteCommitment,
		[]byte("encrypted_note_memo"),
	)
	if err := txShield.Sign(aliceWallet.PrivateKey); err != nil {
		t.Fatalf("failed to sign shield tx: %v", err)
	}

	if err := pool.Add(txShield); err != nil {
		t.Fatalf("failed to add shield tx to mempool: %v", err)
	}

	// ── 10. Produce and Commit Block 2 ─────────────────────────────────────
	proposalBlk2, pState2, err := engine.BuildBlock(2)
	if err != nil {
		t.Fatalf("failed to build block 2: %v", err)
	}
	if err := engine.Commit(proposalBlk2, pState2); err != nil {
		t.Fatalf("failed to commit block 2: %v", err)
	}

	// ── 11. Verify Shielded Pool Balance & Turnstile Invariant ─────────────
	shieldRes := callRPC(t, ts.URL, "onxc_getShieldedBalance", nil)
	var shieldMap map[string]interface{}
	reencodeJSON(shieldRes, &shieldMap)
	if uint64(shieldMap["shielded_balance_nano_onxc"].(float64)) != shieldAmount {
		t.Errorf("shielded balance: want %d, got %v", shieldAmount, shieldMap["shielded_balance_nano_onxc"])
	}
	if uint64(shieldMap["tree_leaf_count"].(float64)) != 1 {
		t.Errorf("tree leaf count: want 1, got %v", shieldMap["tree_leaf_count"])
	}

	// Query Turnstile Status via RPC
	turnstileRes := callRPC(t, ts.URL, "onxc_getTurnstileStatus", nil)
	var turnstileMap map[string]interface{}
	reencodeJSON(turnstileRes, &turnstileMap)
	if turnstileMap["status"] != "SECURE" {
		t.Errorf("turnstile status: want SECURE, got %v", turnstileMap["status"])
	}
	if turnstileMap["invariant_preserved"] != true {
		t.Errorf("turnstile invariant not preserved!")
	}

	// ── 12. Query Recent Blocks and Fee Estimates ──────────────────────────
	feeEstRes := callRPC(t, ts.URL, "onxc_feeEstimate", nil)
	var feeEst rpc.FeeEstimateResult
	reencodeJSON(feeEstRes, &feeEst)
	if feeEst.BaseFee < core.MinBaseFee {
		t.Errorf("fee estimate base fee below minimum: %d", feeEst.BaseFee)
	}

	recentRes := callRPC(t, ts.URL, "onxc_recentBlocks", []uint64{5})
	var recentBlocks []*rpc.BlockInfo
	reencodeJSON(recentRes, &recentBlocks)
	if len(recentBlocks) != 3 { // genesis, block 1, block 2
		t.Errorf("recent blocks count: want 3, got %d", len(recentBlocks))
	}
	// ── 13. Query Tokenomics & Exchange Supply Endpoints ──────────────────
	circSupplyRes := callRPC(t, ts.URL, "onxc_getCirculatingSupply", nil)
	var circMap map[string]interface{}
	reencodeJSON(circSupplyRes, &circMap)
	if circMap["ticker"] != "ONXC" {
		t.Errorf("ticker: want ONXC, got %v", circMap["ticker"])
	}
	if circMap["circulating_supply_onxc"].(float64) <= 0 {
		t.Errorf("circulating supply should be positive")
	}

	tokenomicsRes := callRPC(t, ts.URL, "onxc_getTokenomics", nil)
	var tMap map[string]interface{}
	reencodeJSON(tokenomicsRes, &tMap)
	if tMap["max_supply_onxc"].(float64) != 100_000_000 {
		t.Errorf("max supply: want 100M, got %v", tMap["max_supply_onxc"])
	}

	stakingRes := callRPC(t, ts.URL, "onxc_getStakingInfo", nil)
	var sMap map[string]interface{}
	reencodeJSON(stakingRes, &sMap)
	if sMap["target_bonded_ratio"].(float64) != 0.67 {
		t.Errorf("target bonded ratio: want 0.67, got %v", sMap["target_bonded_ratio"])
	}

	_ = ctx
}
