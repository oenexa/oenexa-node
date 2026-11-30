package rosetta_test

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
	"github.com/oenexa/oenexa/internal/rosetta"
	"github.com/oenexa/oenexa/internal/state"
)

func callRosettaMux(t *testing.T, mux http.Handler, path string, body interface{}) ([]byte, int) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr.Body.Bytes(), rr.Code
}

func TestRosetta_DynamicBaseFeeAndCombineVerification(t *testing.T) {
	w, _ := crypto.NewWallet()
	recv, _ := crypto.NewWallet()
	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address}).Build()
	// Simulate an elevated BaseFee on tip block (e.g., 500 nano-ONXC).
	genesis.Header.BaseFee = 500
	genesis.Hash = genesis.ComputeHash()
	_ = genesis.SignHeader(w.PrivateKey)

	st := state.NewStateDB()
	st.SetAccount(w.Address, &state.Account{Balance: 100 * core.OneONXC})
	pool := mempool.New(100)
	vs, _ := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1},
	})
	engine := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, genesis, nil, nil)

	handler := rosetta.NewHandler(engine, st, pool, nil, nil)
	handler.SetNetwork("testnet")
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	// 1. /network/list reflects configured network name
	reqList, _ := http.NewRequest(http.MethodPost, "/network/list", nil)
	rrList := httptest.NewRecorder()
	mux.ServeHTTP(rrList, reqList)
	var listResp rosetta.NetworkListResponse
	_ = json.Unmarshal(rrList.Body.Bytes(), &listResp)
	if len(listResp.NetworkIdentifiers) == 0 || listResp.NetworkIdentifiers[0].Network != "testnet" {
		t.Fatalf("expected network testnet, got %+v", listResp.NetworkIdentifiers)
	}

	netID := rosetta.NetworkIdentifier{Blockchain: "oenexa", Network: "testnet"}

	// 2. /construction/metadata must use tip BaseFee >= 500, NOT hardcoded 10!
	metaRespRaw, metaCode := callRosettaMux(t, mux, "/construction/metadata", rosetta.ConstructionMetadataRequest{
		NetworkIdentifier: netID,
		Options:           map[string]interface{}{"from": crypto.AddressToHex(w.Address)},
	})
	if metaCode != http.StatusOK {
		t.Fatalf("metadata status %d: %s", metaCode, metaRespRaw)
	}
	var metaResp rosetta.ConstructionMetadataResponse
	_ = json.Unmarshal(metaRespRaw, &metaResp)
	gp, _ := metaResp.Metadata["gas_price"].(float64)
	if uint64(gp) < 500 {
		t.Fatalf("expected suggested gas_price >= tip BaseFee 500, got %v", gp)
	}

	// 3. /construction/combine must reject an invalid ML-DSA-65 signature!
	payRaw, payCode := callRosettaMux(t, mux, "/construction/payloads", map[string]interface{}{
		"network_identifier": netID,
		"operations": []map[string]interface{}{
			{
				"operation_identifier": map[string]int{"index": 0},
				"type":                 "TRANSFER",
				"account":              map[string]string{"address": crypto.AddressToHex(w.Address)},
				"amount":               map[string]interface{}{"value": "-100", "currency": map[string]interface{}{"symbol": "ONXC", "decimals": 9}},
			},
			{
				"operation_identifier": map[string]int{"index": 1},
				"type":                 "TRANSFER",
				"account":              map[string]string{"address": crypto.AddressToHex(recv.Address)},
				"amount":               map[string]interface{}{"value": "100", "currency": map[string]interface{}{"symbol": "ONXC", "decimals": 9}},
			},
		},
		"metadata": map[string]interface{}{"nonce": 0, "gas_price": gp, "public_key": hex.EncodeToString(w.PublicKey), "timestamp": time.Now().Unix()},
	})
	if payCode != http.StatusOK {
		t.Fatalf("payloads status %d: %s", payCode, payRaw)
	}
	var payResp rosetta.ConstructionPayloadsResponse
	_ = json.Unmarshal(payRaw, &payResp)

	badSig := make([]byte, crypto.SignatureSize)
	_, code := callRosettaMux(t, mux, "/construction/combine", rosetta.ConstructionCombineRequest{
		NetworkIdentifier:   netID,
		UnsignedTransaction: payResp.UnsignedTransaction,
		Signatures: []*rosetta.Signature{
			{
				SigningPayload: *payResp.Payloads[0],
				PublicKey:      rosetta.PublicKey{HexBytes: hex.EncodeToString(w.PublicKey), CurveType: "dilithium"},
				SignatureType:  "dilithium",
				HexBytes:       hex.EncodeToString(badSig),
			},
		},
	})
	if code == http.StatusOK {
		t.Fatal("expected /construction/combine to reject forged/zero ML-DSA-65 signature")
	}
}
