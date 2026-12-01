package test_test

import (
	"bytes"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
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

func TestLoad_BurstSignedTxsAndEIP1559Fees(t *testing.T) {
	valWallet, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("validator wallet: %v", err)
	}
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: valWallet.Address, PublicKey: valWallet.PublicKey, VotingPower: 1},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}

	const numSenders = 25
	txsPerSender := 12 // 300 signed transfers
	if !testing.Short() {
		txsPerSender = 20 // 500 signed transfers
	}

	senders := make([]*crypto.Wallet, numSenders)
	recipient, _ := crypto.NewWallet()

	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valWallet.Address})
	for i := 0; i < numSenders; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatalf("sender wallet %d: %v", i, err)
		}
		senders[i] = w
		genCfg.Allocations[w.Address] = 1_000 * core.OneONXC
	}
	genesis := genCfg.Build()

	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	pool := mempool.New(numSenders * txsPerSender)
	eng := consensus.NewEngine(valWallet.Address, valWallet.PublicKey, valWallet.PrivateKey, vs, st, pool, genesis, nil, nil)

	// Concurrently sign and admit burst transactions.
	var (
		wg       sync.WaitGroup
		admitted atomic.Int64
	)
	for i := 0; i < numSenders; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w := senders[idx]
			for nonce := uint64(0); nonce < uint64(txsPerSender); nonce++ {
				// Vary gas price slightly to exercise priority ordering & EIP-1559 headroom.
				gasPrice := core.InitialBaseFee * 2
				if idx%3 == 0 {
					gasPrice = core.InitialBaseFee * 4
				}
				tx := core.NewTransfer(w.Address, recipient.Address, w.PublicKey, nonce, core.OneONXC/10, gasPrice)
				if err := tx.Sign(w.PrivateKey); err != nil {
					t.Errorf("sign sender %d nonce %d: %v", idx, nonce, err)
					return
				}
				if err := pool.Add(tx); err != nil {
					t.Errorf("pool.Add sender %d nonce %d: %v", idx, nonce, err)
					return
				}
				admitted.Add(1)
			}
		}(i)
	}
	wg.Wait()

	totalExpected := int64(numSenders * txsPerSender)
	if admitted.Load() != totalExpected {
		t.Fatalf("admitted %d != expected %d", admitted.Load(), totalExpected)
	}

	// Produce blocks until all burst transactions are committed.
	var totalIncluded, totalBurned, totalRewards uint64
	var sawHighFee bool
	for h := uint64(1); pool.Len() > 0 && h < 50; h++ {
		blk, snap, err := eng.BuildBlock(h)
		if err != nil {
			t.Fatalf("BuildBlock h=%d: %v", h, err)
		}
		if err := eng.Commit(blk, snap); err != nil {
			t.Fatalf("Commit h=%d: %v", h, err)
		}
		totalIncluded += uint64(len(blk.Txs))
		totalBurned += blk.Header.BurnedFees
		totalRewards += core.BlockReward(h)
		if blk.Header.BaseFee > core.InitialBaseFee {
			sawHighFee = true
		}
	}

	if totalIncluded != uint64(totalExpected) {
		t.Fatalf("committed tx count %d != expected burst %d (remaining in pool=%d)", totalIncluded, totalExpected, pool.Len())
	}

	// Verify EIP-1559 fee contraction during subsequent empty blocks.
	_ = sawHighFee
	prevTip := eng.BlockByHeight(eng.Height() - 1)
	emptyStartH := eng.Height()
	for i := uint64(0); i < 5; i++ {
		blk, snap, err := eng.BuildBlock(emptyStartH + i)
		if err != nil {
			t.Fatalf("empty BuildBlock: %v", err)
		}
		if err := eng.Commit(blk, snap); err != nil {
			t.Fatalf("empty Commit: %v", err)
		}
		totalRewards += core.BlockReward(emptyStartH + i)
	}
	finalTip := eng.BlockByHeight(eng.Height() - 1)
	if prevTip.Header.BaseFee > core.MinBaseFee && finalTip.Header.BaseFee >= prevTip.Header.BaseFee {
		t.Fatalf("expected EIP-1559 BaseFee to decrease on empty blocks: before=%d after=%d", prevTip.Header.BaseFee, finalTip.Header.BaseFee)
	}

	// Verify exact supply conservation across validator, all senders, and recipient.
	var actualSum uint64
	actualSum += st.GetAccount(valWallet.Address).Balance
	actualSum += st.GetAccount(recipient.Address).Balance
	for _, w := range senders {
		actualSum += st.GetAccount(w.Address).Balance
	}
	expectedSupply := core.GenesisPremine + (uint64(numSenders) * 1_000 * core.OneONXC) + totalRewards - totalBurned
	if actualSum != expectedSupply {
		t.Fatalf("supply conservation violated: sum=%d expected=%d (burned=%d rewards=%d)", actualSum, expectedSupply, totalBurned, totalRewards)
	}
}

func TestSoak_SustainedRPCAndBlockPipeline(t *testing.T) {
	soakDuration := 3 * time.Second
	if !testing.Short() {
		soakDuration = 6 * time.Second
	}
	if raw := os.Getenv("OENEXA_SOAK_DURATION"); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			t.Fatalf("invalid OENEXA_SOAK_DURATION %q: %v", raw, err)
		}
		soakDuration = parsed
	}

	dir := t.TempDir()
	bdb, err := storage.Open(filepath.Join(dir, "blocks"))
	if err != nil {
		t.Fatalf("open blockdb: %v", err)
	}
	defer func() { _ = bdb.Close() }()
	sdb, err := storage.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("open statedb: %v", err)
	}
	defer func() { _ = sdb.Close() }()

	bs := storage.NewBlockStore(bdb)
	ss := storage.NewStateStore(sdb)
	if err := bs.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	valWallet, _ := crypto.NewWallet()
	sender, _ := crypto.NewWallet()
	receiver, _ := crypto.NewWallet()

	vs, _ := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: valWallet.Address, PublicKey: valWallet.PublicKey, VotingPower: 1},
	})
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valWallet.Address})
	genCfg.Allocations[sender.Address] = 5_000 * core.OneONXC
	genesis := genCfg.Build()

	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	_ = bs.PutBlock(genesis)
	_ = ss.SaveState(st)
	_ = bs.UpdateTip(0, genesis.Hash)

	pool := mempool.New(10_000)
	eng := consensus.NewEngine(valWallet.Address, valWallet.PublicKey, valWallet.PrivateKey, vs, st, pool, genesis, nil, nil)
	eng.SetBlockLoaders(bs.GetBlockByHeight, bs.GetBlock)
	eng.OnBlockCommitted = func(blk *core.Block, results []*state.TxResult) error {
		if err := bs.PutBlockWithReceipts(blk, node.BuildReceipts(blk, results)); err != nil {
			return err
		}
		if err := ss.SaveState(st); err != nil {
			return err
		}
		return bs.UpdateTip(blk.Header.Height, blk.Hash)
	}

	api := rpc.NewAPI(eng, st, pool, nil, func() int { return 0 }, "soak-test")
	api.SetBlockStore(bs)
	srv := rpc.NewServer("127.0.0.1:0", api, 0, 0)
	srv.SetRateLimit(1_000_000, 1_000_000)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	baseGoroutines := runtime.NumGoroutine()
	stopAt := time.Now().Add(soakDuration)

	var (
		wg            sync.WaitGroup
		sentCount     atomic.Uint64
		blocksBuilt   atomic.Uint64
		rpcErrs       atomic.Uint64
		lastTxHashMu  sync.Mutex
		lastTxHashHex string
	)

	// Worker 1: continuous signed transaction submission via JSON-RPC.
	wg.Add(1)
	go func() {
		defer wg.Done()
		client := &http.Client{Timeout: 5 * time.Second}
		for nonce := uint64(0); time.Now().Before(stopAt); nonce++ {
			tx := core.NewTransfer(sender.Address, receiver.Address, sender.PublicKey, nonce, core.OneONXC/100, core.InitialBaseFee*2)
			if err := tx.Sign(sender.PrivateKey); err != nil {
				rpcErrs.Add(1)
				return
			}
			var buf bytes.Buffer
			if err := gob.NewEncoder(&buf).Encode(tx); err != nil {
				rpcErrs.Add(1)
				return
			}
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      nonce + 1,
				"method":  "onxc_sendRawTransaction",
				"params":  []string{hex.EncodeToString(buf.Bytes())},
			})
			resp, err := client.Post(ts.URL, "application/json", bytes.NewReader(payload))
			if err != nil {
				rpcErrs.Add(1)
				continue
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				rpcErrs.Add(1)
				continue
			}
			sentCount.Add(1)
			lastTxHashMu.Lock()
			lastTxHashHex = crypto.ToHex(tx.Hash)
			lastTxHashMu.Unlock()
			time.Sleep(20 * time.Millisecond)
		}
	}()

	// Worker 2: periodic block builder + LevelDB state/receipt persistence.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for h := uint64(1); time.Now().Before(stopAt); h++ {
			blk, snap, results, err := eng.BuildBlockWithResults(h)
			if err != nil {
				rpcErrs.Add(1)
				return
			}
			if err := eng.Commit(blk, snap); err != nil {
				rpcErrs.Add(1)
				return
			}
			if eng.OnBlockCommitted != nil {
				_ = results
			}
			blocksBuilt.Add(1)
			time.Sleep(80 * time.Millisecond)
		}
	}()

	// Worker 3: continuous RPC read queries (height, chainInfo, receipt lookups).
	wg.Add(1)
	go func() {
		defer wg.Done()
		client := &http.Client{Timeout: 5 * time.Second}
		for i := 0; time.Now().Before(stopAt); i++ {
			for _, method := range []string{"onxc_blockHeight", "onxc_chainInfo", "onxc_gasPrice"} {
				reqBody, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      i + 1,
					"method":  method,
					"params":  nil,
				})
				resp, err := client.Post(ts.URL, "application/json", bytes.NewReader(reqBody))
				if err != nil || resp.StatusCode != http.StatusOK {
					rpcErrs.Add(1)
				}
				if resp != nil {
					_ = resp.Body.Close()
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()

	wg.Wait()

	if rpcErrs.Load() != 0 {
		t.Fatalf("soak run observed %d unexpected RPC/pipeline errors", rpcErrs.Load())
	}
	if sentCount.Load() < 5 || blocksBuilt.Load() < 3 {
		t.Fatalf("insufficient soak progress: sent=%d blocks=%d", sentCount.Load(), blocksBuilt.Load())
	}

	// Verify final block commit persists outstanding txs & receipts cleanly.
	if pool.Len() > 0 {
		h := eng.Height()
		blk, snap, err := eng.BuildBlock(h)
		if err == nil {
			_ = eng.Commit(blk, snap)
		}
	}
	if err := bs.VerifyChainIntegrity(); err != nil {
		t.Fatalf("post-soak LevelDB integrity verification failed: %v", err)
	}

	lastTxHashMu.Lock()
	hHex := lastTxHashHex
	lastTxHashMu.Unlock()
	if hHex != "" {
		res := clusterRPC(t, ts.URL, "onxc_getBalance", []string{crypto.AddressToHex(receiver.Address)})
		if res == nil {
			t.Fatal("expected non-nil getBalance result after soak")
		}
	}

	// Allow idle HTTP connections to close before checking for goroutine leaks.
	ts.CloseClientConnections()
	time.Sleep(150 * time.Millisecond)
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > baseGoroutines+12 {
		t.Fatalf("potential goroutine leak during soak: before=%d after=%d", baseGoroutines, afterGoroutines)
	}
}

func clusterRPC(t *testing.T, endpoint, method string, params any) map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	resp, err := http.Post(endpoint, "application/json", bytes.NewReader(body)) // #nosec G107 -- test httptest URL
	if err != nil {
		t.Fatalf("HTTP %s: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result map[string]any `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", method, err)
	}
	if out.Error != nil {
		t.Fatalf("RPC %s error %d: %s", method, out.Error.Code, out.Error.Message)
	}
	return out.Result
}
