package sdk_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/rpc"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
	"github.com/oenexa/oenexa/pkg/sdk"
)

type txVector struct {
	Name               string `json:"name"`
	Version            uint8  `json:"version"`
	Type               uint8  `json:"type"`
	ChainID            uint64 `json:"chain_id"`
	Nonce              uint64 `json:"nonce"`
	FromHex            string `json:"from_hex"`
	ToHex              string `json:"to_hex"`
	AmountNano         string `json:"amount_nano"`
	AmountONXC         string `json:"amount_onxc"`
	GasLimit           uint64 `json:"gas_limit"`
	GasPrice           uint64 `json:"gas_price"`
	TimestampNS        string `json:"timestamp_ns"`
	DataHex            string `json:"data_hex"`
	PublicKeyHex       string `json:"public_key_hex"`
	SignatureHex       string `json:"signature_hex"`
	SigningPayloadHex  string `json:"signing_payload_hex"`
	CanonicalBinaryHex string `json:"canonical_binary_hex"`
	TxHashHex          string `json:"tx_hash_hex"`
}

type vectorFile struct {
	SchemaVersion string     `json:"schema_version"`
	Magic         string     `json:"magic"`
	Decimals      int        `json:"decimals"`
	Vectors       []txVector `json:"vectors"`
}

func TestSDK_AddressAndExactAmountArithmetic(t *testing.T) {
	if err := sdk.ValidateAddress("0x" + strings.Repeat("ab", 32)); err != nil {
		t.Fatalf("valid address rejected: %v", err)
	}
	if err := sdk.ValidateAddress("0x1234"); !errors.Is(err, sdk.ErrInvalidAddress) {
		t.Fatalf("expected ErrInvalidAddress, got %v", err)
	}

	cases := []struct {
		in   string
		nano uint64
		out  string
	}{
		{"0", 0, "0"},
		{"1", 1_000_000_000, "1"},
		{"0.000000001", 1, "0.000000001"},
		{"45.5", 45_500_000_000, "45.5"},
		{"100000000", 100_000_000_000_000_000, "100000000"},
		{"99999999.969", 99_999_999_969_000_000, "99999999.969"},
	}
	for _, tc := range cases {
		got, err := sdk.ParseONXC(tc.in)
		if err != nil {
			t.Fatalf("ParseONXC(%q): %v", tc.in, err)
		}
		if got != tc.nano {
			t.Fatalf("ParseONXC(%q) = %d, want %d", tc.in, got, tc.nano)
		}
		if formatted := sdk.FormatONXC(got); formatted != tc.out {
			t.Fatalf("FormatONXC(%d) = %q, want %q", got, formatted, tc.out)
		}
	}
	for _, bad := range []string{"", "-1", "1.1234567890", "abc", "1.2.3", "+5"} {
		if _, err := sdk.ParseONXC(bad); !errors.Is(err, sdk.ErrInvalidAmount) {
			t.Fatalf("ParseONXC(%q) expected ErrInvalidAmount, got %v", bad, err)
		}
	}
}

func TestSDK_SharedCrossLanguageTestVectors(t *testing.T) {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	kp, err := sdk.KeypairFromSeed(seed)
	if err != nil {
		t.Fatalf("KeypairFromSeed: %v", err)
	}
	defer kp.Zeroize()

	toAddr, err := sdk.ParseAddress("0x" + strings.Repeat("22", 32))
	if err != nil {
		t.Fatalf("ParseAddress: %v", err)
	}

	buildVec := func(name string, chainID, nonce, amount, gasLimit, gasPrice uint64, ts int64, data []byte) txVector {
		tx := &sdk.Transaction{
			Version:   core.ProtocolVersion,
			ChainID:   chainID,
			Type:      sdk.TxTypeTransfer,
			Nonce:     nonce,
			From:      kp.Address(),
			To:        toAddr,
			Amount:    amount,
			GasLimit:  gasLimit,
			GasPrice:  gasPrice,
			Timestamp: ts,
			Data:      data,
		}
		if err := tx.Sign(kp); err != nil {
			t.Fatalf("Sign %s: %v", name, err)
		}
		if err := tx.Verify(chainID); err != nil {
			t.Fatalf("Verify %s: %v", name, err)
		}
		bin, err := tx.EncodeBinary()
		if err != nil {
			t.Fatalf("EncodeBinary %s: %v", name, err)
		}
		roundTrip, err := sdk.DecodeTransaction(bin)
		if err != nil || roundTrip.Hash != tx.Hash {
			t.Fatalf("DecodeTransaction %s failed: err=%v", name, err)
		}
		return txVector{
			Name:               name,
			Version:            tx.Version,
			Type:               tx.Type,
			ChainID:            tx.ChainID,
			Nonce:              tx.Nonce,
			FromHex:            tx.From.Hex(),
			ToHex:              tx.To.Hex(),
			AmountNano:         "0", // overwritten below
			AmountONXC:         sdk.FormatONXC(tx.Amount),
			GasLimit:           tx.GasLimit,
			GasPrice:           tx.GasPrice,
			TimestampNS:        strconv.FormatInt(tx.Timestamp, 10),
			DataHex:            hex.EncodeToString(tx.Data),
			PublicKeyHex:       hex.EncodeToString(tx.PublicKey),
			SignatureHex:       hex.EncodeToString(tx.Signature),
			SigningPayloadHex:  hex.EncodeToString(tx.SigningPayload()),
			CanonicalBinaryHex: hex.EncodeToString(bin),
			TxHashHex:          tx.Hash.Hex(),
		}
	}

	v1 := buildVec("mainnet_transfer_simple", 1, 0, 1_500_000_000, 21000, 10, 1735689600000000000, nil)
	v1.AmountNano = "1500000000"
	v2 := buildVec("testnet_transfer_with_memo", 2, 42, 99_999_999_969_000_000, 25000, 25, 1735689605123456789, []byte("onx-exchange-memo"))
	v2.AmountNano = "99999999969000000"

	vf := vectorFile{
		SchemaVersion: "1.0",
		Magic:         "ONXTX01",
		Decimals:      sdk.Decimals,
		Vectors:       []txVector{v1, v2},
	}

	vecPath := filepath.Join("..", "..", "sdk", "test-vectors", "tx-vectors.json")
	if os.Getenv("GENERATE_VECTORS") == "1" {
		if err := os.MkdirAll(filepath.Dir(vecPath), 0o750); err != nil {
			t.Fatalf("mkdir vectors: %v", err)
		}
		out, err := json.MarshalIndent(vf, "", "  ")
		if err != nil {
			t.Fatalf("marshal vectors: %v", err)
		}
		if err := os.WriteFile(vecPath, append(out, '\n'), 0o600); err != nil {
			t.Fatalf("write vectors: %v", err)
		}
	}

	raw, err := os.ReadFile(vecPath)
	if err != nil {
		t.Fatalf("read shared vectors %s: %v", vecPath, err)
	}
	var loaded vectorFile
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatalf("unmarshal shared vectors: %v", err)
	}
	if len(loaded.Vectors) != 2 {
		t.Fatalf("expected 2 vectors, got %d", len(loaded.Vectors))
	}
	for i, want := range loaded.Vectors {
		got := vf.Vectors[i]
		// Deterministic signing payload & hash verification on decoded binary
		bin, err := hex.DecodeString(want.CanonicalBinaryHex)
		if err != nil {
			t.Fatalf("vector[%d] hex: %v", i, err)
		}
		dec, err := sdk.DecodeTransaction(bin)
		if err != nil {
			t.Fatalf("vector[%d] decode: %v", i, err)
		}
		if err := dec.Verify(want.ChainID); err != nil {
			t.Fatalf("vector[%d] verify failed: %v", i, err)
		}
		if hex.EncodeToString(dec.SigningPayload()) != want.SigningPayloadHex {
			t.Fatalf("vector[%d] signing payload mismatch", i)
		}
		if dec.ComputeHash().Hex() != want.TxHashHex {
			t.Fatalf("vector[%d] tx hash mismatch", i)
		}
		if got.SigningPayloadHex != want.SigningPayloadHex {
			t.Fatalf("vector[%d] deterministic signing payload diverged", i)
		}
	}
}

func TestSDK_LiveRPCIntegrationAndRetrySemantics(t *testing.T) {
	kp, err := sdk.GenerateKeypair()
	if err != nil {
		t.Fatalf("GenerateKeypair: %v", err)
	}
	defer kp.Zeroize()

	addr := [crypto.AddressSize]byte(kp.Address())
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{addr})
	genCfg.Timestamp = time.Now().Add(-30 * time.Second).UnixNano()
	genesis := genCfg.Build()

	st := state.NewStateDB()
	for a, bal := range genCfg.Allocations {
		st.Credit(a, bal)
	}
	st.CommitRoot()
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: addr, PublicKey: kp.PublicKey(), VotingPower: 100},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	pool := mempool.New(100)
	bdb, _ := storage.Open(t.TempDir())
	defer func() { _ = bdb.Close() }()
	bs := storage.NewBlockStore(bdb)
	_ = bs.PutBlock(genesis)
	_ = bs.UpdateTip(0, genesis.Hash)

	eng := consensus.NewEngine(addr, kp.PublicKey(), nil, vs, st, pool, genesis, nil, nil)
	api := rpc.NewAPI(eng, st, pool, nil, func() int { return 2 }, "v1.0.0")
	api.SetBlockStore(bs)
	rpcSrv := rpc.NewServer("127.0.0.1:0", api, 5*time.Second, 5*time.Second)
	rpcSrv.SetAuthToken("sdk-secret-token")

	// Wrap real RPC server in an httptest.Server that injects one transient 503 on read RPC to verify safe retries.
	var readHits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if readHits.Add(1) == 1 {
			http.Error(w, "temporary overload", http.StatusServiceUnavailable)
			return
		}
		rpcSrv.ServeHTTP(w, r)
	}))
	defer ts.Close()

	client, err := sdk.NewClient(sdk.ClientConfig{
		Endpoint:     ts.URL,
		AuthToken:    "sdk-secret-token",
		Timeout:      5 * time.Second,
		MaxRetries:   2,
		RetryBackoff: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	ctx := context.Background()
	info, err := client.ChainInfo(ctx)
	if err != nil {
		t.Fatalf("ChainInfo (with 503 retry): %v", err)
	}
	if info.ChainID != 1 || info.Height != 1 {
		t.Fatalf("unexpected ChainInfo: %+v", info)
	}

	bal, err := client.Balance(ctx, kp.Address())
	if err != nil || bal.BalanceNano != core.GenesisPremine {
		t.Fatalf("Balance = %+v (err=%v), want %d", bal, err, core.GenesisPremine)
	}

	nonce, err := client.Nonce(ctx, kp.Address())
	if err != nil || nonce != 0 {
		t.Fatalf("Nonce = %d (err=%v), want 0", nonce, err)
	}

	fees, err := client.FeeEstimate(ctx)
	if err != nil || fees.BaseFee == 0 {
		t.Fatalf("FeeEstimate = %+v (err=%v)", fees, err)
	}

	recipient, _ := sdk.ParseAddress("0x" + strings.Repeat("33", 32))
	tx := sdk.NewTransfer(sdk.MainnetChainID, kp.Address(), recipient, nonce, sdk.OneONXC, fees.BaseFee+fees.StandardTip)
	if err := tx.Sign(kp); err != nil {
		t.Fatalf("tx.Sign: %v", err)
	}
	txHash, err := client.SendRawTransaction(ctx, tx)
	if err != nil {
		t.Fatalf("SendRawTransaction: %v", err)
	}
	if txHash != tx.Hash {
		t.Fatalf("returned hash %s != %s", txHash, tx.Hash)
	}

	// Unmined tx returns Finalized=false cleanly (no error).
	fin, err := client.FinalityStatus(ctx, txHash)
	if err != nil || fin.Finalized {
		t.Fatalf("expected Finalized=false for pending tx, got %+v err=%v", fin, err)
	}
}
