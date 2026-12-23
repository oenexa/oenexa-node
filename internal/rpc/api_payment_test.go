package rpc_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func buildPaymentTestNode(t *testing.T) (*httptest.Server, *crypto.Wallet, *crypto.Wallet, *storage.BlockStore, *core.Block) {
	t.Helper()
	payer, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("payer wallet: %v", err)
	}
	merchant, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("merchant wallet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{payer.Address})
	genesis := genCfg.Build()
	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	pool := mempool.New(0)
	validator := &consensus.Validator{Address: payer.Address, PublicKey: payer.PublicKey, VotingPower: 1}
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{validator})
	if err != nil {
		t.Fatalf("validator set: %v", err)
	}
	engine := consensus.NewEngine(payer.Address, payer.PublicKey, payer.PrivateKey, vs, st, pool, genesis, nil, nil)

	db, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	bs := storage.NewBlockStore(db)
	if err := bs.PutBlock(genesis); err != nil {
		t.Fatalf("put genesis: %v", err)
	}
	if err := bs.UpdateTip(0, genesis.Hash); err != nil {
		t.Fatalf("update genesis tip: %v", err)
	}

	api := rpc.NewAPI(engine, st, pool, nil, nil, "test")
	api.SetBlockStore(bs)
	srv := rpc.NewServer("127.0.0.1:0", api, 5*time.Second, 5*time.Second)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts, payer, merchant, bs, genesis
}

func rpcCallRaw(t *testing.T, ts *httptest.Server, method string, params interface{}) json.RawMessage {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	resp, err := http.Post(ts.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Error != nil {
		t.Fatalf("RPC %s error %d: %s", method, out.Error.Code, out.Error.Message)
	}
	return out.Result
}

func TestRPC_VerifyPaymentAndAddressTransactions(t *testing.T) {
	ts, payer, merchant, bs, genesis := buildPaymentTestNode(t)
	memo := "pi_invoice_2026_001"
	payAmt := 25 * core.OneONXC

	tx := core.NewTransfer(payer.Address, merchant.Address, payer.PublicKey, 0, payAmt, core.InitialBaseFee)
	tx.Data = []byte(memo)
	if err := tx.Sign(payer.PrivateKey); err != nil {
		t.Fatalf("sign payment tx: %v", err)
	}

	blk1, err := core.NewBlock(1, genesis.Hash, crypto.ZeroHash, time.Now().Unix(), payer.Address, []*core.Transaction{tx}, core.GasTransfer, core.InitialBaseFee, core.GasTransfer*core.InitialBaseFee)
	if err != nil {
		t.Fatalf("new block 1: %v", err)
	}
	rcpt1 := &storage.TxReceipt{
		TxHash:       tx.Hash,
		BlockHash:    blk1.Hash,
		BlockHeight:  1,
		TxIndex:      0,
		GasUsed:      core.GasTransfer,
		FeeCollected: core.GasTransfer * core.InitialBaseFee,
		Success:      true,
	}
	if err := bs.PutBlockWithReceipts(blk1, []*storage.TxReceipt{rcpt1}); err != nil {
		t.Fatalf("put block 1: %v", err)
	}
	if err := bs.UpdateTip(1, blk1.Hash); err != nil {
		t.Fatalf("update tip 1: %v", err)
	}

	// 1. Exact verification passes with string min_amount_nano and UTF-8 memo
	res := rpcCall(t, ts, "onxc_verifyPayment", []map[string]interface{}{{
		"tx_hash":            "0x" + crypto.ToHex(tx.Hash),
		"expected_to":        "0x" + crypto.AddressToHex(merchant.Address),
		"min_amount_nano":    "25000000000",
		"expected_memo_utf8": memo,
		"min_confirmations":  1,
	}})
	if res["verified"] != true || res["status"] != "VERIFIED" {
		t.Fatalf("expected VERIFIED payment, got %+v", res)
	}
	if res["memo_utf8"] != memo || res["amount_nano_onxc"] != "25000000000" {
		t.Fatalf("unexpected verified fields: %+v", res)
	}

	// 2. Hex memo match also succeeds
	hexRes := rpcCall(t, ts, "onxc_verifyPayment", []map[string]interface{}{{
		"tx_hash":           "0x" + crypto.ToHex(tx.Hash),
		"expected_to":       "0x" + crypto.AddressToHex(merchant.Address),
		"min_amount_nano":   payAmt,
		"expected_memo_hex": "0x" + hex.EncodeToString([]byte(memo)),
	}})
	if hexRes["verified"] != true {
		t.Fatalf("expected hex memo verification success, got %+v", hexRes)
	}

	// 3. Underpayment rejected fail-closed
	under := rpcCall(t, ts, "onxc_verifyPayment", []map[string]interface{}{{
		"tx_hash":         "0x" + crypto.ToHex(tx.Hash),
		"expected_to":     "0x" + crypto.AddressToHex(merchant.Address),
		"min_amount_nano": "30000000000",
	}})
	if under["verified"] != false || under["status"] != "UNDERPAID" {
		t.Fatalf("expected UNDERPAID, got %+v", under)
	}

	// 4. Wrong recipient rejected
	wrongTo := rpcCall(t, ts, "onxc_verifyPayment", []map[string]interface{}{{
		"tx_hash":         "0x" + crypto.ToHex(tx.Hash),
		"expected_to":     "0x" + crypto.AddressToHex(payer.Address),
		"min_amount_nano": "25000000000",
	}})
	if wrongTo["verified"] != false || wrongTo["status"] != "RECIPIENT_MISMATCH" {
		t.Fatalf("expected RECIPIENT_MISMATCH, got %+v", wrongTo)
	}

	// 5. Wrong memo rejected
	wrongMemo := rpcCall(t, ts, "onxc_verifyPayment", []map[string]interface{}{{
		"tx_hash":            "0x" + crypto.ToHex(tx.Hash),
		"expected_to":        "0x" + crypto.AddressToHex(merchant.Address),
		"min_amount_nano":    "25000000000",
		"expected_memo_utf8": "pi_other_invoice",
	}})
	if wrongMemo["verified"] != false || wrongMemo["status"] != "MEMO_MISMATCH" {
		t.Fatalf("expected MEMO_MISMATCH, got %+v", wrongMemo)
	}

	// 6. Insufficient confirmations rejected
	lowConf := rpcCall(t, ts, "onxc_verifyPayment", []map[string]interface{}{{
		"tx_hash":           "0x" + crypto.ToHex(tx.Hash),
		"expected_to":       "0x" + crypto.AddressToHex(merchant.Address),
		"min_amount_nano":   "25000000000",
		"min_confirmations": 3,
	}})
	if lowConf["verified"] != false || lowConf["status"] != "INSUFFICIENT_CONFIRMATIONS" {
		t.Fatalf("expected INSUFFICIENT_CONFIRMATIONS, got %+v", lowConf)
	}

	// 7. Reverted tx receipt rejected fail-closed
	revertedTx := core.NewTransfer(payer.Address, merchant.Address, payer.PublicKey, 1, payAmt, core.InitialBaseFee)
	if err := revertedTx.Sign(payer.PrivateKey); err != nil {
		t.Fatalf("sign reverted tx: %v", err)
	}
	blk2, err := core.NewBlock(2, blk1.Hash, crypto.ZeroHash, time.Now().Unix()+2, payer.Address, []*core.Transaction{revertedTx}, core.GasTransfer, core.InitialBaseFee, core.GasTransfer*core.InitialBaseFee)
	if err != nil {
		t.Fatalf("new block 2: %v", err)
	}
	rcpt2 := &storage.TxReceipt{TxHash: revertedTx.Hash, BlockHash: blk2.Hash, BlockHeight: 2, TxIndex: 0, GasUsed: core.GasTransfer, Success: false, Error: "insufficient balance"}
	if err := bs.PutBlockWithReceipts(blk2, []*storage.TxReceipt{rcpt2}); err != nil {
		t.Fatalf("put block 2: %v", err)
	}
	if err := bs.UpdateTip(2, blk2.Hash); err != nil {
		t.Fatalf("update tip 2: %v", err)
	}

	revRes := rpcCall(t, ts, "onxc_verifyPayment", []map[string]interface{}{{
		"tx_hash":         "0x" + crypto.ToHex(revertedTx.Hash),
		"expected_to":     "0x" + crypto.AddressToHex(merchant.Address),
		"min_amount_nano": "25000000000",
	}})
	if revRes["verified"] != false || revRes["status"] != "REVERTED" {
		t.Fatalf("expected REVERTED, got %+v", revRes)
	}

	// 8. Address transaction history lists inbound txs newest-first with memo & status
	rawItems := rpcCallRaw(t, ts, "onxc_getAddressTransactions", []interface{}{"0x" + crypto.AddressToHex(merchant.Address), 10})
	var items []map[string]interface{}
	if err := json.Unmarshal(rawItems, &items); err != nil {
		t.Fatalf("unmarshal address txs: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 merchant txs, got %d", len(items))
	}
	if items[0]["status"] != "0x0" || items[0]["direction"] != "INBOUND" {
		t.Fatalf("expected newest reverted inbound tx first, got %+v", items[0])
	}
	if items[1]["status"] != "0x1" || items[1]["memo_utf8"] != memo {
		t.Fatalf("expected confirmed payment tx second with memo, got %+v", items[1])
	}
}

func assertRPCErrorCode(t *testing.T, ts *httptest.Server, method string, params interface{}, wantCode int) {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	resp, err := http.Post(ts.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("http post %s: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode %s error: %v", method, err)
	}
	if out.Error == nil || out.Error.Code != wantCode {
		t.Fatalf("%s expected error code %d, got %+v", method, wantCode, out.Error)
	}
}

func TestRPC_VerifyPaymentStrictValidationAndMissingTx(t *testing.T) {
	ts, _, merchant, _, _ := buildPaymentTestNode(t)
	validHash := "0x" + hex.EncodeToString(bytes.Repeat([]byte{0xab}, 32))
	zeroHash := "0x" + hex.EncodeToString(make([]byte, 32))
	validTo := "0x" + crypto.AddressToHex(merchant.Address)
	zeroTo := "0x" + hex.EncodeToString(make([]byte, crypto.AddressSize))

	// Zero tx_hash must fail closed with InvalidParams.
	assertRPCErrorCode(t, ts, "onxc_verifyPayment", []interface{}{map[string]interface{}{
		"tx_hash":     zeroHash,
		"expected_to": validTo,
	}}, -32602)

	// Zero expected_to must fail closed with InvalidParams.
	assertRPCErrorCode(t, ts, "onxc_verifyPayment", []interface{}{map[string]interface{}{
		"tx_hash":     validHash,
		"expected_to": zeroTo,
	}}, -32602)

	// Oversized expected_memo_utf8 exceeding MaxTxDataSize must be rejected.
	assertRPCErrorCode(t, ts, "onxc_verifyPayment", []interface{}{map[string]interface{}{
		"tx_hash":            validHash,
		"expected_to":        validTo,
		"expected_memo_utf8": string(bytes.Repeat([]byte("a"), core.MaxTxDataSize+1)),
	}}, -32602)

	// Unindexed hash lookup with attached blockStore returns empty/null result without error.
	raw := rpcCallRaw(t, ts, "onxc_getTransactionByHash", []interface{}{validHash})
	if trimmed := string(bytes.TrimSpace(raw)); trimmed != "" && trimmed != "null" {
		t.Fatalf("expected empty/null result for unknown tx hash, got %q", trimmed)
	}
}

func TestRPC_NilSubsystemGuardsFailCleanly(t *testing.T) {
	api := rpc.NewAPI(nil, nil, nil, nil, nil, "test")
	for _, method := range []string{
		"onxc_chainInfo",
		"onxc_blockHeight",
		"onxc_getQuantumSecurityReport",
		"onxc_getCirculatingSupply",
		"onxc_getTotalSupply",
		"onxc_getTokenomics",
		"onxc_getStakingInfo",
		"onxc_gasPrice",
	} {
		resp := api.Dispatch(&rpc.Request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: method})
		if resp == nil || resp.Error != nil {
			t.Fatalf("%s with nil subsystems returned unexpected error: %+v", method, resp)
		}
	}
	for _, method := range []string{"onxc_getBalance", "onxc_getTransactionCount", "onxc_sendRawTransaction"} {
		resp := api.Dispatch(&rpc.Request{
			JSONRPC: "2.0",
			ID:      json.RawMessage("1"),
			Method:  method,
			Params:  json.RawMessage(`["0x00"]`),
		})
		if resp == nil || resp.Error == nil {
			t.Fatalf("%s with nil state/pool should return JSON-RPC error", method)
		}
	}
}
