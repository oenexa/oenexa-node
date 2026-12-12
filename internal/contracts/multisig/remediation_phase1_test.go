package multisig

import (
	"encoding/binary"
	"testing"
)

func TestPhase1_Multisig_DuplicateOwnersAndReentrancyBlocked(t *testing.T) {
	defer resetHostHooks()

	store := make(map[string][]byte)
	ReadState = func(key []byte, _ uint32) ([]byte, error) {
		v, ok := store[string(key)]
		if !ok {
			return nil, nil
		}
		return append([]byte(nil), v...), nil
	}
	WriteState = func(key, value []byte) {
		store[string(key)] = append([]byte(nil), value...)
	}

	// 1. Duplicate owner key during InitMultisig must be rejected (-4).
	dupKey := make([]byte, 1952)
	dupKey[0] = 0x33
	initDup := make([]byte, 8+2*1952)
	binary.BigEndian.PutUint32(initDup[0:4], 2)
	binary.BigEndian.PutUint32(initDup[4:8], 2)
	copy(initDup[8:], dupKey)
	copy(initDup[8+1952:], dupKey)
	PtrToBytes = func(_, _ uint32) []byte { return initDup }
	if res := InitMultisig(0, uint32(len(initDup))); res != -4 {
		t.Fatalf("expected duplicate-owner InitMultisig rejection (-4), got %d", res)
	}

	// 2. Initialize distinct 1-of-1 multisig and test reentrant ExecuteTransfer inside DoTransfer.
	initValid := make([]byte, 8+1952)
	binary.BigEndian.PutUint32(initValid[0:4], 1)
	binary.BigEndian.PutUint32(initValid[4:8], 1)
	copy(initValid[8:], dupKey)
	PtrToBytes = func(_, _ uint32) []byte { return initValid }
	if res := InitMultisig(0, uint32(len(initValid))); res != 0 {
		t.Fatalf("InitMultisig valid expected 0, got %d", res)
	}

	execPayload := make([]byte, 44+3309)
	execPayload[0] = 0x55
	binary.BigEndian.PutUint64(execPayload[32:40], 100)
	binary.BigEndian.PutUint32(execPayload[40:44], 1)
	PtrToBytes = func(_, _ uint32) []byte { return execPayload }
	VerifySig = func(_, _, _ []byte) bool { return true }

	reentrantResult := int32(0)
	calls := 0
	DoTransfer = func(_ []byte, _ uint64) bool {
		calls++
		reentrantResult = ExecuteTransfer(0, uint32(len(execPayload)))
		return true
	}

	if res := ExecuteTransfer(0, uint32(len(execPayload))); res != 0 {
		t.Fatalf("outer ExecuteTransfer expected 0, got %d", res)
	}
	if reentrantResult != -10 {
		t.Fatalf("expected reentrant call to be blocked with -10, got %d", reentrantResult)
	}
	if calls != 1 {
		t.Fatalf("expected exactly 1 DoTransfer execution, got %d", calls)
	}
}
