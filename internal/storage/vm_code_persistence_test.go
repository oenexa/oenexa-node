package storage_test

import (
	"context"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
	"github.com/oenexa/oenexa/internal/vm"
)

func TestStateStore_ContractCodeAndStorageRootAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	w, _ := crypto.NewWallet()

	db1, err := storage.Open(dir)
	if err != nil {
		t.Fatalf("Open 1: %v", err)
	}
	ss1 := storage.NewStateStore(db1)
	st1, err := ss1.LoadState()
	if err != nil {
		t.Fatalf("LoadState 1: %v", err)
	}
	st1.SetAccount(w.Address, &state.Account{Balance: 100 * core.OneONXC})

	ctx := context.Background()
	vm1, err := vm.NewVM(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer vm1.Close(ctx)

	deployTx := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   core.ChainID,
		Type:      core.TxDeploy,
		Nonce:     0,
		From:      w.Address,
		GasLimit:  core.GasDeploy + 50_000,
		GasPrice:  core.InitialBaseFee,
		Data:      vm.CounterContractWASM,
		Timestamp: 1000,
		PublicKey: w.PublicKey,
	}
	_ = deployTx.Sign(w.PrivateKey)
	resDeploy, err := state.ApplyTransaction(st1, deployTx, core.BlockGasLimit, vm1, core.InitialBaseFee)
	if err != nil || !resDeploy.Success {
		t.Fatalf("deploy failed: res=%+v err=%v", resDeploy, err)
	}

	var contractAddr [crypto.AddressSize]byte
	copy(contractAddr[:], resDeploy.ReturnData)

	incData := append([]byte{byte(len("increment"))}, []byte("increment")...)
	call1 := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   core.ChainID,
		Type:      core.TxCall,
		Nonce:     1,
		From:      w.Address,
		To:        contractAddr,
		GasLimit:  core.GasCall + 50_000,
		GasPrice:  core.InitialBaseFee,
		Data:      incData,
		Timestamp: 1001,
		PublicKey: w.PublicKey,
	}
	_ = call1.Sign(w.PrivateKey)
	res1, err := state.ApplyTransaction(st1, call1, core.BlockGasLimit, vm1, core.InitialBaseFee)
	if err != nil || !res1.Success {
		t.Fatalf("call 1 failed: res=%+v err=%v", res1, err)
	}

	if err := ss1.SaveState(st1); err != nil {
		t.Fatalf("SaveState 1: %v", err)
	}
	_ = db1.Close()

	// Reopen DB and construct a fresh empty VM (simulating full node restart).
	db2, err := storage.Open(dir)
	if err != nil {
		t.Fatalf("Open 2: %v", err)
	}
	defer func() { _ = db2.Close() }()
	ss2 := storage.NewStateStore(db2)
	st2, err := ss2.LoadState()
	if err != nil {
		t.Fatalf("LoadState 2: %v", err)
	}
	acctAfter1 := st2.GetAccount(contractAddr)
	if acctAfter1.StorageRoot == crypto.ZeroHash {
		t.Fatal("expected non-zero persisted Account.StorageRoot after SaveState + restart")
	}

	vm2, err := vm.NewVM(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer vm2.Close(ctx)

	call2 := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   core.ChainID,
		Type:      core.TxCall,
		Nonce:     2,
		From:      w.Address,
		To:        contractAddr,
		GasLimit:  core.GasCall + 50_000,
		GasPrice:  core.InitialBaseFee,
		Data:      incData,
		Timestamp: 1002,
		PublicKey: w.PublicKey,
	}
	_ = call2.Sign(w.PrivateKey)
	res2, err := state.ApplyTransaction(st2, call2, core.BlockGasLimit, vm2, core.InitialBaseFee)
	if err != nil || !res2.Success {
		t.Fatalf("call 2 across restart failed: res=%+v err=%v", res2, err)
	}
	if err := ss2.SaveState(st2); err != nil {
		t.Fatalf("SaveState 2: %v", err)
	}
	if got := st2.GetStorage(contractAddr, 0); got != 2 {
		t.Fatalf("expected persisted counter slot 0 == 2, got %d", got)
	}
}
