package rosetta_test

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/rosetta"
)

func TestRosetta_ConstructionPipeline(t *testing.T) {
	ts, _, _, pool, _, userWallet := setupRosettaTestServer(t)

	// 1. /construction/derive
	resp, data := postJSON(t, ts.URL+"/construction/derive", rosetta.ConstructionDeriveRequest{
		NetworkIdentifier: rosetta.NetworkIdentifier{
			Blockchain: "oenexa",
			Network:    "mainnet",
		},
		PublicKey: rosetta.PublicKey{
			HexBytes:  hex.EncodeToString(userWallet.PublicKey),
			CurveType: "dilithium",
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("derive status: %d", resp.StatusCode)
	}
	var deriveResp rosetta.ConstructionDeriveResponse
	_ = json.Unmarshal(data, &deriveResp)
	if deriveResp.AccountIdentifier.Address != crypto.ToHex(userWallet.Address) {
		t.Fatalf("derived address mismatch: %s vs %s", deriveResp.AccountIdentifier.Address, crypto.ToHex(userWallet.Address))
	}

	// 2. /construction/preprocess
	recipientWallet, _ := crypto.NewWallet()
	succ := "SUCCESS"
	ops := []*rosetta.Operation{
		{
			OperationIdentifier: rosetta.OperationIdentifier{Index: 0},
			Type:                "TRANSFER",
			Status:              &succ,
			Account:             &rosetta.AccountIdentifier{Address: crypto.ToHex(userWallet.Address)},
			Amount: &rosetta.Amount{
				Value:    "-1000000",
				Currency: rosetta.Currency{Symbol: "ONXC", Decimals: 9},
			},
		},
		{
			OperationIdentifier: rosetta.OperationIdentifier{Index: 1},
			Type:                "TRANSFER",
			Status:              &succ,
			Account:             &rosetta.AccountIdentifier{Address: crypto.ToHex(recipientWallet.Address)},
			Amount: &rosetta.Amount{
				Value:    "1000000",
				Currency: rosetta.Currency{Symbol: "ONXC", Decimals: 9},
			},
		},
	}

	resp, data = postJSON(t, ts.URL+"/construction/preprocess", rosetta.ConstructionPreprocessRequest{
		NetworkIdentifier: rosetta.NetworkIdentifier{
			Blockchain: "oenexa",
			Network:    "mainnet",
		},
		Operations: ops,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preprocess status: %d", resp.StatusCode)
	}
	var preResp rosetta.ConstructionPreprocessResponse
	_ = json.Unmarshal(data, &preResp)

	// 3. /construction/metadata
	resp, data = postJSON(t, ts.URL+"/construction/metadata", rosetta.ConstructionMetadataRequest{
		NetworkIdentifier: rosetta.NetworkIdentifier{
			Blockchain: "oenexa",
			Network:    "mainnet",
		},
		Options: preResp.Options,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metadata status: %d", resp.StatusCode)
	}
	var metaResp rosetta.ConstructionMetadataResponse
	_ = json.Unmarshal(data, &metaResp)
	if metaResp.Metadata["nonce"].(float64) != 3 {
		t.Fatalf("expected nonce 3, got %v", metaResp.Metadata["nonce"])
	}
	metaResp.Metadata["public_key"] = hex.EncodeToString(userWallet.PublicKey)

	// 4. /construction/payloads
	resp, data = postJSON(t, ts.URL+"/construction/payloads", rosetta.ConstructionPayloadsRequest{
		NetworkIdentifier: rosetta.NetworkIdentifier{
			Blockchain: "oenexa",
			Network:    "mainnet",
		},
		Operations: ops,
		Metadata:   metaResp.Metadata,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("payloads status: %d", resp.StatusCode)
	}
	var payResp rosetta.ConstructionPayloadsResponse
	_ = json.Unmarshal(data, &payResp)
	if len(payResp.Payloads) != 1 {
		t.Fatalf("expected 1 signing payload")
	}

	// Sign payload with user's ML-DSA-65 private key
	payloadBytes, _ := hex.DecodeString(payResp.Payloads[0].HexBytes)
	sig, err := crypto.Sign(userWallet.PrivateKey, payloadBytes)
	if err != nil {
		t.Fatalf("sign payload: %v", err)
	}

	// 5. /construction/combine
	resp, data = postJSON(t, ts.URL+"/construction/combine", rosetta.ConstructionCombineRequest{
		NetworkIdentifier: rosetta.NetworkIdentifier{
			Blockchain: "oenexa",
			Network:    "mainnet",
		},
		UnsignedTransaction: payResp.UnsignedTransaction,
		Signatures: []*rosetta.Signature{
			{
				SigningPayload: *payResp.Payloads[0],
				PublicKey: rosetta.PublicKey{
					HexBytes:  hex.EncodeToString(userWallet.PublicKey),
					CurveType: "dilithium",
				},
				SignatureType: "dilithium",
				HexBytes:      hex.EncodeToString(sig),
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("combine status: %d", resp.StatusCode)
	}
	var combResp rosetta.ConstructionCombineResponse
	_ = json.Unmarshal(data, &combResp)

	// 6. /construction/hash
	resp, data = postJSON(t, ts.URL+"/construction/hash", rosetta.ConstructionHashRequest{
		NetworkIdentifier: rosetta.NetworkIdentifier{
			Blockchain: "oenexa",
			Network:    "mainnet",
		},
		SignedTransaction: combResp.SignedTransaction,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hash status: %d", resp.StatusCode)
	}
	var hashResp rosetta.ConstructionHashResponse
	_ = json.Unmarshal(data, &hashResp)
	if len(hashResp.TransactionIdentifier.Hash) != 64 {
		t.Fatalf("invalid tx hash length: %s", hashResp.TransactionIdentifier.Hash)
	}

	// 7. /construction/submit
	resp, _ = postJSON(t, ts.URL+"/construction/submit", rosetta.ConstructionSubmitRequest{
		NetworkIdentifier: rosetta.NetworkIdentifier{
			Blockchain: "oenexa",
			Network:    "mainnet",
		},
		SignedTransaction: combResp.SignedTransaction,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("submit status: %d", resp.StatusCode)
	}
	if pool.Len() != 1 {
		t.Fatalf("expected tx in mempool, pool len=%d", pool.Len())
	}
}
