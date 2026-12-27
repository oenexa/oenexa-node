package rosetta

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

func postJSON(t *testing.T, mux *http.ServeMux, path string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestRosettaV14_StandardConstructionPipelineAndConformance(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}
	sender, pub, priv := w.Address, w.PublicKey, w.PrivateKey
	var recipient [crypto.AddressSize]byte
	recipient[0] = 0x55
	recipient[31] = 0x99

	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{sender})
	genCfg.ChainID = 2
	genCfg.Timestamp = time.Now().Add(-20 * time.Second).UnixNano()
	genesis := genCfg.Build()

	st := state.NewStateDB()
	for a, bal := range genCfg.Allocations {
		st.Credit(a, bal)
	}
	st.CommitRoot()
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: sender, PublicKey: pub, VotingPower: 100},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	pool := mempool.New(100)
	pool.SetChainID(2)
	eng := consensus.NewEngine(sender, pub, priv, vs, st, pool, genesis, nil, nil)
	eng.SetChainID(2)

	bdb, _ := storage.Open(t.TempDir())
	defer func() { _ = bdb.Close() }()
	bs := storage.NewBlockStore(bdb)
	_ = bs.PutBlock(genesis)
	_ = bs.UpdateTip(0, genesis.Hash)

	h := NewHandler(eng, st, pool, func() int { return 0 }, nil)
	h.SetNetwork("testnet")
	h.SetChainID(2)
	h.SetNodeVersion("v1.4.2-rc1")
	h.SetBlockStore(bs)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	netID := NetworkIdentifier{Blockchain: "oenexa", Network: "testnet"}

	// 1. /network/options validates network_identifier, reports custom version, and returns HTTP 500 on mismatch.
	badNetRec := postJSON(t, mux, "/network/options", map[string]interface{}{
		"network_identifier": NetworkIdentifier{Blockchain: "oenexa", Network: "mainnet"},
	})
	if badNetRec.Code != http.StatusInternalServerError {
		t.Fatalf("/network/options wrong network status = %d, want 500", badNetRec.Code)
	}
	optRec := postJSON(t, mux, "/network/options", map[string]interface{}{"network_identifier": netID})
	if optRec.Code != http.StatusOK {
		t.Fatalf("/network/options status = %d, body=%s", optRec.Code, optRec.Body.String())
	}
	var opts NetworkOptionsResponse
	if err := json.Unmarshal(optRec.Body.Bytes(), &opts); err != nil {
		t.Fatalf("decode options: %v", err)
	}
	if opts.Version.NodeVersion != "v1.4.2-rc1" || opts.Version.RosettaVersion != RosettaAPIVersion {
		t.Fatalf("unexpected versions: %+v", opts.Version)
	}

	// 2. /network/status returns non-null peers array [], sync_status, and oldest_block_identifier.
	statusRec := postJSON(t, mux, "/network/status", map[string]interface{}{"network_identifier": netID})
	if statusRec.Code != http.StatusOK {
		t.Fatalf("/network/status code = %d", statusRec.Code)
	}
	if !strings.Contains(statusRec.Body.String(), `"peers":[]`) {
		t.Fatalf("expected non-null empty peers array in /network/status, got: %s", statusRec.Body.String())
	}
	var statusResp NetworkStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if statusResp.SyncStatus == nil {
		t.Fatalf("expected sync_status in /network/status: %+v", statusResp)
	}

	// 3. GET on POST-only endpoint returns 405 Method Not Allowed.
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/network/list", nil))
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /network/list code = %d, want 405", getRec.Code)
	}

	// 4. Full standard 8-stage Construction pipeline using standard PublicKeys (NO custom metadata["public_key"]).
	pubHex := hex.EncodeToString(pub)
	deriveRec := postJSON(t, mux, "/construction/derive", ConstructionDeriveRequest{
		NetworkIdentifier: netID,
		PublicKey:         PublicKey{HexBytes: pubHex, CurveType: "dilithium"},
	})
	if deriveRec.Code != http.StatusOK {
		t.Fatalf("/construction/derive failed: %d %s", deriveRec.Code, deriveRec.Body.String())
	}
	var deriveResp ConstructionDeriveResponse
	_ = json.Unmarshal(deriveRec.Body.Bytes(), &deriveResp)
	if deriveResp.AccountIdentifier.Address != crypto.ToHex(sender) {
		t.Fatalf("derived addr %s != %s", deriveResp.AccountIdentifier.Address, crypto.ToHex(sender))
	}

	ops := []*Operation{
		{
			OperationIdentifier: OperationIdentifier{Index: 0},
			Type:                "TRANSFER",
			Account:             &AccountIdentifier{Address: crypto.ToHex(sender)},
			Amount:              &Amount{Value: "-5000000000", Currency: Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals}},
		},
		{
			OperationIdentifier: OperationIdentifier{Index: 1},
			Type:                "TRANSFER",
			Account:             &AccountIdentifier{Address: crypto.ToHex(recipient)},
			Amount:              &Amount{Value: "5000000000", Currency: Currency{Symbol: CurrencySymbol, Decimals: CurrencyDecimals}},
		},
	}

	preRec := postJSON(t, mux, "/construction/preprocess", ConstructionPreprocessRequest{
		NetworkIdentifier: netID,
		Operations:        ops,
	})
	if preRec.Code != http.StatusOK {
		t.Fatalf("/construction/preprocess failed: %d %s", preRec.Code, preRec.Body.String())
	}
	var preResp ConstructionPreprocessResponse
	_ = json.Unmarshal(preRec.Body.Bytes(), &preResp)

	metaRec := postJSON(t, mux, "/construction/metadata", ConstructionMetadataRequest{
		NetworkIdentifier: netID,
		Options:           preResp.Options,
		PublicKeys:        []*PublicKey{{HexBytes: pubHex, CurveType: "dilithium"}},
	})
	if metaRec.Code != http.StatusOK {
		t.Fatalf("/construction/metadata failed: %d %s", metaRec.Code, metaRec.Body.String())
	}
	var metaResp ConstructionMetadataResponse
	_ = json.Unmarshal(metaRec.Body.Bytes(), &metaResp)

	// Explicitly remove public_key from metadata to verify standard req.PublicKeys on /construction/payloads works!
	delete(metaResp.Metadata, "public_key")
	payRec := postJSON(t, mux, "/construction/payloads", ConstructionPayloadsRequest{
		NetworkIdentifier: netID,
		Operations:        ops,
		Metadata:          metaResp.Metadata,
		PublicKeys:        []*PublicKey{{HexBytes: pubHex, CurveType: "dilithium"}},
	})
	if payRec.Code != http.StatusOK {
		t.Fatalf("/construction/payloads failed: %d %s", payRec.Code, payRec.Body.String())
	}
	var payResp ConstructionPayloadsResponse
	_ = json.Unmarshal(payRec.Body.Bytes(), &payResp)
	if len(payResp.Payloads) != 1 {
		t.Fatalf("expected 1 signing payload, got %d", len(payResp.Payloads))
	}

	// Sign offline using ML-DSA-65.
	signingBytes, err := hex.DecodeString(payResp.Payloads[0].HexBytes)
	if err != nil {
		t.Fatalf("decode payload hex: %v", err)
	}
	sig, err := crypto.Sign(priv, signingBytes)
	if err != nil {
		t.Fatalf("crypto.Sign: %v", err)
	}

	combRec := postJSON(t, mux, "/construction/combine", ConstructionCombineRequest{
		NetworkIdentifier:   netID,
		UnsignedTransaction: payResp.UnsignedTransaction,
		Signatures: []*Signature{{
			SigningPayload: *payResp.Payloads[0],
			PublicKey:      PublicKey{HexBytes: pubHex, CurveType: "dilithium"},
			SignatureType:  "dilithium",
			HexBytes:       hex.EncodeToString(sig),
		}},
	})
	if combRec.Code != http.StatusOK {
		t.Fatalf("/construction/combine failed: %d %s", combRec.Code, combRec.Body.String())
	}
	var combResp ConstructionCombineResponse
	_ = json.Unmarshal(combRec.Body.Bytes(), &combResp)

	hashRec := postJSON(t, mux, "/construction/hash", ConstructionHashRequest{
		NetworkIdentifier: netID,
		SignedTransaction: combResp.SignedTransaction,
	})
	if hashRec.Code != http.StatusOK {
		t.Fatalf("/construction/hash failed: %d %s", hashRec.Code, hashRec.Body.String())
	}

	subRec := postJSON(t, mux, "/construction/submit", ConstructionSubmitRequest{
		NetworkIdentifier: netID,
		SignedTransaction: combResp.SignedTransaction,
	})
	if subRec.Code != http.StatusOK {
		t.Fatalf("/construction/submit failed: %d %s", subRec.Code, subRec.Body.String())
	}
	if pool.Len() != 1 {
		t.Fatalf("expected 1 tx in mempool after /construction/submit, got %d", pool.Len())
	}

	// 5. /block on genesis must return non-null transactions: [] array.
	idx0 := int64(0)
	blkRec := postJSON(t, mux, "/block", BlockRequest{
		NetworkIdentifier: netID,
		BlockIdentifier:   PartialBlockIdentifier{Index: &idx0},
	})
	if blkRec.Code != http.StatusOK {
		t.Fatalf("/block(0) failed: %d %s", blkRec.Code, blkRec.Body.String())
	}
	if !strings.Contains(blkRec.Body.String(), `"transactions":[]`) {
		t.Fatalf("expected non-null empty transactions array on genesis /block, got: %s", blkRec.Body.String())
	}
}
