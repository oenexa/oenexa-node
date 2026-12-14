package rpc_test

import (
	"testing"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/rpc"
	"github.com/oenexa/oenexa/internal/shielded"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/zk"
)

func TestPhase7_RPCShieldedWitnessAndProofTelemetry(t *testing.T) {
	w, _ := crypto.NewWallet()
	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address})
	genesis := genCfg.Build()
	st := state.NewStateDB()
	pool := mempool.New(0)
	validator := &consensus.Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1}
	vs, _ := consensus.NewValidatorSet([]*consensus.Validator{validator})
	engine := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, pool, genesis, nil, nil)
	api := rpc.NewAPI(engine, st, pool, nil, nil, "test")

	// 1. Default fail-closed telemetry.
	repResp := api.Dispatch(&rpc.Request{JSONRPC: "2.0", Method: "onxc_getQuantumSecurityReport"})
	if repResp.Error != nil {
		t.Fatalf("quantum telemetry err: %v", repResp.Error)
	}
	rep := repResp.Result.(*rpc.QuantumSecurityReport)
	if rep.ShieldedPoolActive || rep.ShieldedProofSystem != "disabled-fail-closed" {
		t.Fatalf("expected disabled-fail-closed telemetry, got active=%v sys=%q", rep.ShieldedPoolActive, rep.ShieldedProofSystem)
	}

	// 2. Enable Groth16 verifier and append two note commitments.
	keys, err := zk.SetupDevShieldedKeys()
	if err != nil {
		t.Fatal(err)
	}
	st.SetShieldedVerifier(state.NewStrictShieldedVerifier(zk.NewShieldedZKVerifier(keys.VK)))

	cm0 := crypto.Hash256([]byte("shielded-cm-0"))
	cm1 := crypto.Hash256([]byte("shielded-cm-1"))
	if _, err := st.AppendNoteCommitment(cm0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendNoteCommitment(cm1); err != nil {
		t.Fatal(err)
	}

	rep2 := api.Dispatch(&rpc.Request{JSONRPC: "2.0", Method: "onxc_getQuantumSecurityReport"}).Result.(*rpc.QuantumSecurityReport)
	if !rep2.ShieldedPoolActive || rep2.ShieldedProofSystem != "groth16-bn254" {
		t.Fatalf("expected active groth16-bn254 telemetry, got active=%v sys=%q", rep2.ShieldedPoolActive, rep2.ShieldedProofSystem)
	}

	// 3. Query onxc_getShieldedWitness by commitment hex and by integer index.
	wByHex := api.Dispatch(&rpc.Request{
		JSONRPC: "2.0",
		Method:  "onxc_getShieldedWitness",
		Params:  []byte(`["` + crypto.ToHex(cm1) + `"]`),
	})
	if wByHex.Error != nil {
		t.Fatalf("onxc_getShieldedWitness by hex failed: %v", wByHex.Error)
	}
	resHex := wByHex.Result.(map[string]interface{})
	if resHex["leaf_index"].(uint32) != 1 || resHex["verified"] != true {
		t.Fatalf("unexpected witness result by hex: %+v", resHex)
	}
	if path := resHex["merkle_path"].([]string); len(path) != shielded.TreeDepth {
		t.Fatalf("expected %d path elements, got %d", shielded.TreeDepth, len(path))
	}

	wByIdx := api.Dispatch(&rpc.Request{
		JSONRPC: "2.0",
		Method:  "onxc_getShieldedWitness",
		Params:  []byte(`[0]`),
	})
	if wByIdx.Error != nil {
		t.Fatalf("onxc_getShieldedWitness by index failed: %v", wByIdx.Error)
	}
	resIdx := wByIdx.Result.(map[string]interface{})
	if resIdx["commitment"] != crypto.ToHex(cm0) || resIdx["verified"] != true {
		t.Fatalf("unexpected witness result by index: %+v", resIdx)
	}

	// Out-of-range index and unknown commitment must fail cleanly.
	if r := api.Dispatch(&rpc.Request{JSONRPC: "2.0", Method: "onxc_getShieldedWitness", Params: []byte(`[99]`)}); r.Error == nil {
		t.Fatal("expected out-of-range leaf index to return RPC error")
	}
	if r := api.Dispatch(&rpc.Request{JSONRPC: "2.0", Method: "onxc_getShieldedWitness", Params: []byte(`["0x0000000000000000000000000000000000000000000000000000000000000000"]`)}); r.Error == nil {
		t.Fatal("expected missing commitment to return RPC error")
	}
}
