package rpc_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/rpc"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

func TestRPC_BearerAuthAndReadinessEndpoints(t *testing.T) {
	ts, srv := buildRealServer(t)
	srv.SetAuthToken("super-secret-token")
	srv.SetReadinessFn(func() bool { return true })

	// 1. Unauthenticated JSON-RPC request returns 401
	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"onxc_blockHeight"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized without Bearer token, got %d", resp.StatusCode)
	}

	// 2. Wrong Bearer token returns 401
	reqWrong, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"onxc_blockHeight"}`))
	reqWrong.Header.Set("Authorization", "Bearer wrong-token")
	respWrong, _ := http.DefaultClient.Do(reqWrong)
	_ = respWrong.Body.Close()
	if respWrong.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized on wrong Bearer token, got %d", respWrong.StatusCode)
	}

	// 3. Valid Bearer token succeeds (200) and avoids wildcard CORS fallback when origin sent
	reqOK, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"onxc_blockHeight"}`))
	reqOK.Header.Set("Authorization", "Bearer super-secret-token")
	reqOK.Header.Set("Origin", "https://untrusted.example")
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatal(err)
	}
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK with valid Bearer token, got %d", respOK.StatusCode)
	}
	if acao := respOK.Header.Get("Access-Control-Allow-Origin"); acao == "*" {
		t.Fatal("authenticated RPC server must not return Access-Control-Allow-Origin: *")
	}

	// 4. /readyz and /livez remain unauthenticated health probes
	for _, path := range []string{"/healthz", "/livez", "/readyz"} {
		rHealth, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = rHealth.Body.Close()
		if rHealth.StatusCode != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d", path, rHealth.StatusCode)
		}
	}
}

func TestRPC_IndexedReceiptsStatusAndBlockByHash(t *testing.T) {
	w, _ := crypto.NewWallet()
	recv, _ := crypto.NewWallet()
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address})
	genesis := genCfg.Build()
	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	_ = st.CommitRoot()

	db, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	bs := storage.NewBlockStore(db)
	_ = bs.PutBlock(genesis)
	_ = bs.UpdateTip(0, genesis.Hash)

	txFailCall := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   core.ChainID,
		Type:      core.TxCall,
		Nonce:     0,
		From:      w.Address,
		To:        recv.Address, // EOA -> fails with GasUsed == GasCall
		Amount:    0,
		GasLimit:  100_000,
		GasPrice:  core.InitialBaseFee + 5,
		Data:      []byte{1, 'f'},
		Timestamp: time.Now().UnixNano(),
		PublicKey: w.PublicKey,
	}
	_ = txFailCall.Sign(w.PrivateKey)

	pool := mempool.New(100)
	_ = pool.Add(txFailCall)

	validator := &consensus.Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1}
	vs, _ := consensus.NewValidatorSet([]*consensus.Validator{validator})
	engine := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, genesis, nil, nil)
	blk1, snap1, results, err := engine.BuildBlockWithResults(1)
	if err != nil {
		t.Fatalf("BuildBlockWithResults: %v", err)
	}
	rx := &storage.TxReceipt{
		TxHash:       txFailCall.Hash,
		BlockHash:    blk1.Hash,
		BlockHeight:  blk1.Header.Height,
		TxIndex:      0,
		GasUsed:      results[0].GasUsed,
		FeeCollected: results[0].FeeCollected,
		BurnedFee:    results[0].BurnedFee,
		ValidatorTip: results[0].ValidatorTip,
		Success:      results[0].Success,
		Error:        "call target is not a contract",
	}
	if err := bs.PutBlockWithReceipts(blk1, []*storage.TxReceipt{rx}); err != nil {
		t.Fatal(err)
	}
	if err := engine.Commit(blk1, snap1); err != nil {
		t.Fatal(err)
	}

	api := rpc.NewAPI(engine, st, pool, nil, nil, "1.0.0")
	api.SetBlockStore(bs)
	srv := rpc.NewServer("127.0.0.1:0", api, 5*time.Second, 5*time.Second)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	// Query receipt via indexed BlockStore -> MUST show status="0x0" and actual GasUsed (not 100_000).
	rcpt := rpcCall(t, ts, "onxc_getTransactionReceipt", []string{"0x" + crypto.ToHex(txFailCall.Hash)})
	if rcpt["status"] != "0x0" {
		t.Fatalf("expected reverted tx status 0x0, got %v", rcpt["status"])
	}
	if rcpt["gasUsed"] == "0x186a0" { // 100_000 in hex
		t.Fatalf("receipt reported fabricated GasLimit instead of real GasUsed (%v)", rcpt["gasUsed"])
	}

	// BlockByHash via BlockStore index
	blkRes := rpcCall(t, ts, "onxc_blockByHash", []string{"0x" + crypto.ToHex(blk1.Hash)})
	if blkRes["hash"] != crypto.ToHex(blk1.Hash) {
		t.Fatalf("blockByHash mismatch: %v", blkRes["hash"])
	}
	_ = bytes.Equal
}

func TestRPC_QuantumTelemetryAccurate(t *testing.T) {
	ts, _ := buildTestHandler(t)
	res := rpcCall(t, ts, "onxc_getQuantumSecurityReport", nil)

	level, _ := res["quantum_security_level"].(string)
	if !strings.Contains(level, "ML-DSA-65") || strings.Contains(level, "NIST-Level-5") {
		t.Fatalf("quantum_security_level must truthfully report ML-DSA-65 Category 3, got %q", level)
	}
}

func TestRPC_ChainInfoHeightZeroAndStakingAndBurnedSupply(t *testing.T) {
	w, _ := crypto.NewWallet()
	val := &consensus.Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1}
	vs, _ := consensus.NewValidatorSet([]*consensus.Validator{val})
	stEmpty := state.NewStateDB()
	poolEmpty := mempool.New(10)
	engineEmpty := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, stEmpty, poolEmpty, nil, nil, nil)
	apiEmpty := rpc.NewAPI(engineEmpty, stEmpty, poolEmpty, nil, nil, "1.0.0")
	srvEmpty := rpc.NewServer("127.0.0.1:0", apiEmpty, 5*time.Second, 5*time.Second)
	tsEmpty := httptest.NewServer(srvEmpty)
	t.Cleanup(tsEmpty.Close)

	info0 := rpcCall(t, tsEmpty, "onxc_chainInfo", nil)
	if info0["ticker"] != core.Ticker {
		t.Fatalf("expected ticker %s with nil genesis, got %v", core.Ticker, info0["ticker"])
	}

	// Verify staking unbonding matches consensus and burned fees reduce circulating supply.
	recipient, _ := crypto.NewWallet()
	st := state.NewStateDB()
	st.SetAccount(w.Address, &state.Account{Balance: 100 * core.OneONXC})
	pool := mempool.New(100)
	tx := &core.Transaction{
		Version:   1,
		ChainID:   core.ChainID,
		Type:      core.TxTransfer,
		Nonce:     0,
		From:      w.Address,
		To:        recipient.Address,
		Amount:    core.OneONXC,
		GasLimit:  core.GasTransfer,
		GasPrice:  core.InitialBaseFee + 5,
		Timestamp: time.Now().UnixNano(),
		PublicKey: w.PublicKey,
	}
	_ = tx.Sign(w.PrivateKey)
	_ = pool.Add(tx)

	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address}).Build()
	engine := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, genesis, nil, nil)
	blk1, snap1, err := engine.BuildBlock(1)
	if err != nil {
		t.Fatalf("BuildBlock: %v", err)
	}
	if err := engine.Commit(blk1, snap1); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if blk1.Header.BurnedFees == 0 {
		t.Fatalf("expected non-zero burned fees in committed block")
	}

	api := rpc.NewAPI(engine, st, pool, nil, nil, "1.0.0")
	srv := rpc.NewServer("127.0.0.1:0", api, 5*time.Second, 5*time.Second)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	staking := rpcCall(t, ts, "onxc_getStakingInfo", nil)
	if staking["unbonding_period_blocks"] != float64(consensus.DefaultUnbondingDelayBlocks) {
		t.Fatalf("expected unbonding_period_blocks=%d, got %v", consensus.DefaultUnbondingDelayBlocks, staking["unbonding_period_blocks"])
	}

	circ := rpcCall(t, ts, "onxc_getCirculatingSupply", nil)
	tipH := engine.Height() - 1
	gross := core.CirculatingSupply(tipH)
	wantNet := core.NetCirculatingSupply(tipH, blk1.Header.BurnedFees)
	if circ["burned_fees_nano"] != float64(blk1.Header.BurnedFees) {
		t.Fatalf("expected burned_fees_nano=%d, got %v", blk1.Header.BurnedFees, circ["burned_fees_nano"])
	}
	if circ["gross_circulating_supply_nano"] != float64(gross) || circ["circulating_supply_nano"] != float64(wantNet) {
		t.Fatalf("supply mismatch: gross=%v net=%v wantNet=%d", circ["gross_circulating_supply_nano"], circ["circulating_supply_nano"], wantNet)
	}
}
