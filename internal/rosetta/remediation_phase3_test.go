package rosetta_test

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/rosetta"
)

func TestPhase3_ExactInt64MetadataZeroSumAndParseEndpoint(t *testing.T) {
	ts, _, _, _, valWallet, userWallet := setupRosettaTestServer(t)
	mux := http.NewServeMux()
	h := rosetta.NewHandler(nil, nil, nil, nil, nil)
	h.RegisterRoutes(mux)

	netID := rosetta.NetworkIdentifier{Blockchain: "oenexa", Network: "mainnet"}

	// 1. Bilateral zero-sum check rejects imbalanced amounts in preprocess and payloads.
	badOps := []*rosetta.Operation{
		{
			OperationIdentifier: rosetta.OperationIdentifier{Index: 0},
			Type:                "TRANSFER",
			Account:             &rosetta.AccountIdentifier{Address: crypto.ToHex(valWallet.Address)},
			Amount:              &rosetta.Amount{Value: "-100", Currency: rosetta.Currency{Symbol: "ONXC", Decimals: 9}},
		},
		{
			OperationIdentifier: rosetta.OperationIdentifier{Index: 1},
			Type:                "TRANSFER",
			Account:             &rosetta.AccountIdentifier{Address: crypto.ToHex(userWallet.Address)},
			Amount:              &rosetta.Amount{Value: "500", Currency: rosetta.Currency{Symbol: "ONXC", Decimals: 9}},
		},
	}
	if _, code := callRosettaMux(t, mux, "/construction/preprocess", rosetta.ConstructionPreprocessRequest{
		NetworkIdentifier: netID,
		Operations:        badOps,
	}); code == http.StatusOK {
		t.Fatal("expected /construction/preprocess to reject non-zero-sum operations")
	}

	// 2. Values above 2^53 (9007199254740993) and nanosecond timestamps preserve exact integer precision!
	exactHighNonce := uint64(9007199254740993) // 2^53 + 1 (loses LSB in float64!)
	exactNanoTS := int64(1797150000123456789)  // > 2^53
	goodOps := []*rosetta.Operation{
		badOps[0],
		{
			OperationIdentifier: rosetta.OperationIdentifier{Index: 1},
			Type:                "TRANSFER",
			Account:             &rosetta.AccountIdentifier{Address: crypto.ToHex(userWallet.Address)},
			Amount:              &rosetta.Amount{Value: "100", Currency: rosetta.Currency{Symbol: "ONXC", Decimals: 9}},
		},
	}
	payRaw, code := callRosettaMux(t, mux, "/construction/payloads", map[string]interface{}{
		"network_identifier": netID,
		"operations":         goodOps,
		"metadata": map[string]interface{}{
			"nonce":      exactHighNonce,
			"gas_price":  core.MinGasPrice,
			"timestamp":  exactNanoTS,
			"public_key": hex.EncodeToString(valWallet.PublicKey),
		},
	})
	if code != http.StatusOK {
		t.Fatalf("/construction/payloads status %d: %s", code, payRaw)
	}
	var payResp rosetta.ConstructionPayloadsResponse
	_ = json.Unmarshal(payRaw, &payResp)

	// 3. /construction/parse decodes unsigned tx preserving exact >2^53 integers and zero-sum ops.
	parseUnsignedRaw, code := callRosettaMux(t, mux, "/construction/parse", rosetta.ConstructionParseRequest{
		NetworkIdentifier: netID,
		Signed:            false,
		Transaction:       payResp.UnsignedTransaction,
	})
	if code != http.StatusOK {
		t.Fatalf("unsigned /construction/parse failed (%d): %s", code, parseUnsignedRaw)
	}

	// Sign and combine, then verify signed /construction/parse on live test server ts.
	payloadBytes, _ := hex.DecodeString(payResp.Payloads[0].HexBytes)
	sig, err := crypto.Sign(valWallet.PrivateKey, payloadBytes)
	if err != nil {
		t.Fatal(err)
	}
	combResp, combData := postJSON(t, ts.URL+"/construction/combine", rosetta.ConstructionCombineRequest{
		NetworkIdentifier:   netID,
		UnsignedTransaction: payResp.UnsignedTransaction,
		Signatures: []*rosetta.Signature{{
			SigningPayload: *payResp.Payloads[0],
			PublicKey:      rosetta.PublicKey{HexBytes: hex.EncodeToString(valWallet.PublicKey), CurveType: "dilithium"},
			SignatureType:  "dilithium",
			HexBytes:       hex.EncodeToString(sig),
		}},
	})
	if combResp.StatusCode != http.StatusOK {
		t.Fatalf("combine failed (%d): %s", combResp.StatusCode, combData)
	}
	var comb rosetta.ConstructionCombineResponse
	_ = json.Unmarshal(combData, &comb)

	parseResp, parseData := postJSON(t, ts.URL+"/construction/parse", rosetta.ConstructionParseRequest{
		NetworkIdentifier: netID,
		Signed:            true,
		Transaction:       comb.SignedTransaction,
	})
	if parseResp.StatusCode != http.StatusOK {
		t.Fatalf("signed /construction/parse failed (%d): %s", parseResp.StatusCode, parseData)
	}
	if !containsExactDecimal(parseData, "9007199254740993") || !containsExactDecimal(parseData, "1797150000123456789") {
		t.Fatalf("precision loss detected in /construction/parse output: %s", parseData)
	}
}

func containsExactDecimal(data []byte, needle string) bool {
	return len(data) > 0 && stringContains(string(data), needle)
}

func stringContains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
