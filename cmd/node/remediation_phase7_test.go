package main

import (
	"bytes"
	"encoding/gob"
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
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/rpc"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/zk"
)

func TestPhase7_CLIZKSetupVerifyAndWalletShieldUnshieldFlow(t *testing.T) {
	tmpDir := t.TempDir()
	zkDir := tmpDir + "/zk-keys"

	// 1. CLI zk setup-dev + verify-keys (with pin enforcement).
	shieldDigest, rollupDigest, err := runZKSetupDev(zkDir, true)
	if err != nil {
		t.Fatalf("runZKSetupDev: %v", err)
	}
	if shieldDigest == "" || rollupDigest == "" {
		t.Fatalf("expected non-empty VK digests, got shield=%q rollup=%q", shieldDigest, rollupDigest)
	}
	gotShield, gotRollup, hasRollup, err := runZKVerifyKeys(zkDir, shieldDigest)
	if err != nil || !hasRollup || gotShield != shieldDigest || gotRollup != rollupDigest {
		t.Fatalf("runZKVerifyKeys mismatch: err=%v hasRollup=%v gotShield=%q gotRollup=%q", err, hasRollup, gotShield, gotRollup)
	}
	if _, _, _, err := runZKVerifyKeys(zkDir, "0000000000000000000000000000000000000000000000000000000000000000"); err == nil {
		t.Fatal("expected runZKVerifyKeys pin mismatch to fail")
	}

	// 2. Stand up real state.DB + rpc.API server executing submitted shielded txs.
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	bob, _ := crypto.NewWallet()
	ksPath := tmpDir + "/keystore.json"
	pw := "phase7-cli-zk-pass"
	if err := keystore.Encrypt(ksPath, pw, w); err != nil {
		t.Fatal(err)
	}

	vks, err := zk.LoadShieldedVerifyingKeys(zkDir, shieldDigest)
	if err != nil {
		t.Fatal(err)
	}
	st := state.NewStateDB()
	st.SetAccount(w.Address, &state.Account{Balance: 100_000, Nonce: 0})
	st.SetShieldedVerifier(state.NewStrictShieldedVerifier(zk.NewShieldedZKVerifier(vks)))

	pool := mempool.New(0)
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address})
	gen := genCfg.Build()
	vs, _ := consensus.NewValidatorSet([]*consensus.Validator{{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1}})
	engine := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, gen, nil, nil)
	api := rpc.NewAPI(engine, st, pool, nil, nil, "test")

	srv := httptest.NewServer(http.HandlerFunc(func(hw http.ResponseWriter, r *http.Request) {
		var req rpc.Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "onxc_sendRawTransaction" {
			var params []string
			_ = json.Unmarshal(req.Params, &params)
			raw, _ := hex.DecodeString(strings.TrimPrefix(params[0], "0x"))
			var tx core.Transaction
			if dErr := gob.NewDecoder(bytes.NewReader(raw)).Decode(&tx); dErr != nil {
				hw.WriteHeader(http.StatusBadRequest)
				return
			}
			res, aErr := state.ApplyTransaction(st, &tx, 1_000_000, nil, core.MinBaseFee)
			if aErr != nil || !res.Success {
				_ = json.NewEncoder(hw).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32000, "message": "apply tx failed"},
				})
				return
			}
			_ = json.NewEncoder(hw).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"tx_hash": crypto.ToHex(tx.ComputeHash())},
			})
			return
		}
		resp := api.Dispatch(&req)
		hw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(hw).Encode(resp)
	}))
	defer srv.Close()

	// Preserve and reset package-level Cobra CLI globals.
	origDataDir, origKeystore, origPass, origRPC := flagDataDir, flagKeystore, flagPassword, flagRPCAddr
	origZKDir, origZKSHA3, origRho, origRcm := flagWalletZKDir, flagWalletZKSHA3, flagShieldRho, flagShieldRcm
	origAmt, origTo, origNonce := flagShieldAmount, flagUnshieldTo, flagShieldNonce
	defer func() {
		flagDataDir, flagKeystore, flagPassword, flagRPCAddr = origDataDir, origKeystore, origPass, origRPC
		flagWalletZKDir, flagWalletZKSHA3, flagShieldRho, flagShieldRcm = origZKDir, origZKSHA3, origRho, origRcm
		flagShieldAmount, flagUnshieldTo, flagShieldNonce = origAmt, origTo, origNonce
	}()

	flagDataDir = tmpDir
	flagKeystore = "keystore.json"
	flagPassword = pw
	flagRPCAddr = srv.URL
	flagWalletZKDir = zkDir
	flagWalletZKSHA3 = shieldDigest

	rho1, _ := zk.RandomCanonicalScalar()
	rcm1, _ := zk.RandomCanonicalScalar()
	rho1B, _ := zk.CanonicalBytesFromBigInt(rho1)
	rcm1B, _ := zk.CanonicalBytesFromBigInt(rcm1)

	// 3. Execute real CLI wallet shield (nonce=0) with Groth16 proof.
	flagShieldAmount = 1500
	flagShieldRho = "0x" + hex.EncodeToString(rho1B[:])
	flagShieldRcm = "0x" + hex.EncodeToString(rcm1B[:])
	_ = walletShieldCmd.Flags().Set("nonce", "0")
	flagShieldNonce = 0
	if err := walletShieldCmd.RunE(walletShieldCmd, nil); err != nil {
		t.Fatalf("walletShieldCmd (ZK mode): %v", err)
	}
	if st.GetShieldedBalance() != 1500 || st.CommitmentTree().LeafCount() != 1 {
		t.Fatalf("unexpected state after ZK shield: pool=%d leaves=%d", st.GetShieldedBalance(), st.CommitmentTree().LeafCount())
	}

	// 4. Execute real CLI wallet unshield (nonce=1) fetching Merkle witness from onxc_getShieldedWitness.
	flagUnshieldTo = crypto.AddressToHex(bob.Address)
	_ = walletUnshieldCmd.Flags().Set("nonce", "1")
	flagShieldNonce = 1
	if err := walletUnshieldCmd.RunE(walletUnshieldCmd, nil); err != nil {
		t.Fatalf("walletUnshieldCmd (ZK mode): %v", err)
	}
	if st.GetShieldedBalance() != 0 || st.GetBalance(bob.Address) != 1500 {
		t.Fatalf("unexpected state after ZK unshield: pool=%d bob=%d", st.GetShieldedBalance(), st.GetBalance(bob.Address))
	}
	_ = time.Second
}

func TestPhase7_CLITxSendDynamicChainID(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	bob, _ := crypto.NewWallet()
	tmpDir := t.TempDir()
	pw := "phase7-txsend-pass"
	if err := keystore.Encrypt(tmpDir+"/keystore.json", pw, w); err != nil {
		t.Fatal(err)
	}

	var sentTx *core.Transaction
	srv := httptest.NewServer(http.HandlerFunc(func(hw http.ResponseWriter, r *http.Request) {
		var req rpc.Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		hw.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "onxc_chainInfo":
			_ = json.NewEncoder(hw).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"chain_id": 1337}})
		case "onxc_getTransactionCount":
			_ = json.NewEncoder(hw).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"nonce": 0}})
		case "onxc_gasPrice":
			_ = json.NewEncoder(hw).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"base_fee": 10}})
		case "onxc_sendRawTransaction":
			var params []string
			_ = json.Unmarshal(req.Params, &params)
			raw, _ := hex.DecodeString(strings.TrimPrefix(params[0], "0x"))
			var tx core.Transaction
			_ = gob.NewDecoder(bytes.NewReader(raw)).Decode(&tx)
			sentTx = &tx
			_ = json.NewEncoder(hw).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tx_hash": crypto.ToHex(tx.ComputeHash())}})
		default:
			hw.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origData, origKS, origPW, origRPC := flagDataDir, flagKeystore, flagPassword, flagRPCAddr
	origTo, origAmt, origNonce := flagTxTo, flagTxAmount, flagTxNonce
	defer func() {
		flagDataDir, flagKeystore, flagPassword, flagRPCAddr = origData, origKS, origPW, origRPC
		flagTxTo, flagTxAmount, flagTxNonce = origTo, origAmt, origNonce
	}()

	flagDataDir = tmpDir
	flagKeystore = "keystore.json"
	flagPassword = pw
	flagRPCAddr = srv.URL
	flagTxTo = crypto.AddressToHex(bob.Address)
	flagTxAmount = 250
	flagTxNonce = 0
	if err := txSendCmd.RunE(txSendCmd, nil); err != nil {
		t.Fatalf("txSendCmd: %v", err)
	}
	if sentTx == nil || sentTx.ChainID != 1337 || sentTx.ValidateForChain(1337) != nil {
		t.Fatalf("expected txSendCmd to stamp and sign ChainID=1337, got %+v", sentTx)
	}
}
