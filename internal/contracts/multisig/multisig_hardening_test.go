package multisig

import (
	"encoding/binary"
	"testing"
)

func TestSecurity_MultisigReplayAndFailClosedDefaultVerifier(t *testing.T) {
	defer resetHostHooks()

	// 1. Default VerifySig must fail closed (NEVER accept forged sig[:len(pubKey)] == pubKey).
	resetHostHooks()
	fakePub := make([]byte, 1952)
	fakePub[0] = 0x42
	fakeSig := make([]byte, 3309)
	copy(fakeSig[:1952], fakePub)
	if VerifySig(fakePub, []byte("payload"), fakeSig) {
		t.Fatal("default VerifySig accepted forged pubkey prefix signature (mock behavior in production code)")
	}

	// 2. Same signed transfer payload must NEVER execute twice (replay protection).
	store := make(map[string][]byte)
	WriteState = func(key, value []byte) {
		store[string(key)] = append([]byte(nil), value...)
	}
	ReadState = func(key []byte, _ uint32) ([]byte, error) {
		v, ok := store[string(key)]
		if !ok {
			return nil, nil
		}
		return v, nil
	}
	VerifySig = func(pk, msg, sig []byte) bool {
		return len(pk) == 1952 && len(msg) > 40 && len(sig) == 3309
	}
	transfers := 0
	DoTransfer = func(_ []byte, _ uint64) bool {
		transfers++
		return true
	}

	owner0 := make([]byte, 1952)
	owner0[0] = 0xAA
	initPayload := make([]byte, 8+1952)
	binary.BigEndian.PutUint32(initPayload[0:4], 1)
	binary.BigEndian.PutUint32(initPayload[4:8], 1)
	copy(initPayload[8:], owner0)

	PtrToBytes = func(_, _ uint32) []byte { return initPayload }
	if res := InitMultisig(0, uint32(len(initPayload))); res != 0 {
		t.Fatalf("InitMultisig expected 0, got %d", res)
	}

	execPayload := make([]byte, 44+3309)
	execPayload[0] = 0x07
	binary.BigEndian.PutUint64(execPayload[32:40], 500)
	binary.BigEndian.PutUint32(execPayload[40:44], 1)
	execPayload[44] = 0x01

	PtrToBytes = func(_, _ uint32) []byte { return execPayload }
	if res := ExecuteTransfer(0, uint32(len(execPayload))); res != 0 {
		t.Fatalf("first ExecuteTransfer expected 0, got %d", res)
	}
	if res := ExecuteTransfer(0, uint32(len(execPayload))); res == 0 {
		t.Fatal("replayed ExecuteTransfer succeeded! Expected non-zero replay rejection")
	}
	if transfers != 1 {
		t.Fatalf("expected exactly 1 transfer executed, got %d", transfers)
	}
}
