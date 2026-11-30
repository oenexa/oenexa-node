package state

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/vm"
)

func buildInitTrapWASM() []byte {
	// Module exporting "_init" which immediately executes `unreachable` (0x00).
	return []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x04, 0x01, 0x60, 0x00, 0x00, // type 0: ()->()
		0x03, 0x02, 0x01, 0x00, // func 0: type 0
		0x07, 0x09, 0x01, 0x05, '_', 'i', 'n', 'i', 't', 0x00, 0x00, // export "_init"
		0x0a, 0x05, 0x01, 0x03, 0x00, 0x00, 0x0b, // code 0: unreachable; end
	}
}

func TestDeploy_InitRevertFailsDeployment(t *testing.T) {
	ctx := context.Background()
	execVM, err := vm.NewVM(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer execVM.Close(ctx)

	w, _ := crypto.NewWallet()
	st := NewStateDB()
	st.SetAccount(w.Address, &Account{Balance: 100 * core.OneONXC})
	_ = st.CommitRoot()

	trapWASM := buildInitTrapWASM()
	deployTx := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   core.ChainID,
		Type:      core.TxDeploy,
		Nonce:     0,
		From:      w.Address,
		Amount:    0,
		GasLimit:  core.GasDeploy + 10_000,
		GasPrice:  core.InitialBaseFee,
		Data:      trapWASM,
		Timestamp: 1000,
		PublicKey: w.PublicKey,
	}
	_ = deployTx.Sign(w.PrivateKey)

	res, err := ApplyTransaction(st, deployTx, core.BlockGasLimit, execVM, core.InitialBaseFee)
	if err != nil {
		t.Fatalf("unexpected outer error (expected revert TxResult): %v", err)
	}
	if res.Success || res.Error == nil {
		t.Fatal("expected deploy to revert when _init traps!")
	}

	var nonceBytes [8]byte
	binary.BigEndian.PutUint64(nonceBytes[:], deployTx.Nonce)
	contractAddr := crypto.HashMany(w.Address[:], nonceBytes[:])
	if acct := st.GetAccount(contractAddr); acct.CodeHash != crypto.ZeroHash {
		t.Fatal("reverted deploy must not leave CodeHash set on contract account")
	}
}

func TestDeploy_StoresCodeAndUpdatesStorageRoot(t *testing.T) {
	ctx := context.Background()
	execVM1, err := vm.NewVM(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer execVM1.Close(ctx)

	w, _ := crypto.NewWallet()
	st := NewStateDB()
	st.SetAccount(w.Address, &Account{Balance: 100 * core.OneONXC})
	_ = st.CommitRoot()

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

	res, err := ApplyTransaction(st, deployTx, core.BlockGasLimit, execVM1, core.InitialBaseFee)
	if err != nil || !res.Success {
		t.Fatalf("deploy counter failed: res=%+v err=%v", res, err)
	}
	_ = st.CommitRoot()

	var contractAddr [crypto.AddressSize]byte
	copy(contractAddr[:], res.ReturnData)
	acctBefore := st.GetAccount(contractAddr)
	if stored := st.GetCode(acctBefore.CodeHash); len(stored) != len(vm.CounterContractWASM) {
		t.Fatalf("expected contract code stored in StateDB, got %d bytes", len(stored))
	}

	// Call increment with a BRAND NEW VM instance simulating process restart.
	execVM2, err := vm.NewVM(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer execVM2.Close(ctx)

	callData := append([]byte{byte(len("increment"))}, []byte("increment")...)
	callTx := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   core.ChainID,
		Type:      core.TxCall,
		Nonce:     1,
		From:      w.Address,
		To:        contractAddr,
		GasLimit:  core.GasCall + 50_000,
		GasPrice:  core.InitialBaseFee,
		Data:      callData,
		Timestamp: 1001,
		PublicKey: w.PublicKey,
	}
	_ = callTx.Sign(w.PrivateKey)

	resCall, err := ApplyTransaction(st, callTx, core.BlockGasLimit, execVM2, core.InitialBaseFee)
	if err != nil || !resCall.Success {
		t.Fatalf("call increment on fresh VM failed: res=%+v err=%v", resCall, err)
	}
	rootAfter := st.CommitRoot()
	_ = rootAfter

	acctAfter := st.GetAccount(contractAddr)
	if acctAfter.StorageRoot == crypto.ZeroHash || acctAfter.StorageRoot == acctBefore.StorageRoot {
		t.Fatalf("expected Account.StorageRoot to update on contract storage write, before=%x after=%x",
			acctBefore.StorageRoot[:8], acctAfter.StorageRoot[:8])
	}
	if got := st.GetStorage(contractAddr, 0); got != 1 {
		t.Fatalf("expected counter storage slot 0 == 1, got %d", got)
	}
	_ = errors.New
}
