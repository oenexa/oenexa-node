package multisig

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// State Keys
var (
	KeyThreshold  = []byte("m_threshold")
	KeyOwners     = []byte("owners_count")
	KeyNonce      = []byte("tx_nonce")
	KeyChainID    = []byte("chain_id")
	KeyContractID = []byte("contract_id")
	KeyLocked     = []byte("tx_locked")
	// owners are stored as "owner_0", "owner_1", etc.
)

const spentSentinelLen uint32 = 8

var spentSentinel = []byte("SPENT_V1")

func ownerKey(i uint32) []byte {
	return []byte(fmt.Sprintf("owner_%d", i))
}

func spentKey(msgToSign, sigs []byte) []byte {
	h := sha256.New()
	_, _ = h.Write([]byte("OENEXA_MULTISIG_SPENT_V2:"))
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], uint64(len(msgToSign)))
	_, _ = h.Write(b8[:])
	_, _ = h.Write(msgToSign)
	binary.BigEndian.PutUint64(b8[:], uint64(len(sigs)))
	_, _ = h.Write(b8[:])
	_, _ = h.Write(sigs)
	sum := h.Sum(nil)
	return []byte(fmt.Sprintf("spent_%x", sum[:16]))
}

// InitMultisig initializes the M-of-N multisig wallet.
// Payload format: [threshold uint32] [owner_count uint32] [pubkey1 1952 bytes] [pubkey2 1952 bytes] ...
func InitMultisig(payloadPtr, payloadLen uint32) int32 {
	payload := PtrToBytes(payloadPtr, payloadLen)
	if len(payload) < 8 {
		return -1 // Invalid payload
	}

	threshold := binary.BigEndian.Uint32(payload[0:4])
	ownerCount := binary.BigEndian.Uint32(payload[4:8])

	// Check payload length using 64-bit math to prevent uint32 multiplication wraparound.
	expectedLen := uint64(8) + (uint64(ownerCount) * 1952) // 1952 is ML-DSA-65 public key size
	if uint64(len(payload)) != expectedLen {
		return -2 // Payload length mismatch
	}
	if threshold == 0 || threshold > ownerCount {
		return -1 // Invalid threshold bounds
	}

	// Guard against re-initialization (fail closed on storage read errors).
	existing, err := ReadState(KeyThreshold, 4)
	if err != nil {
		return -3
	}
	if len(existing) == 4 && binary.BigEndian.Uint32(existing) > 0 {
		return -3 // Already initialized
	}

	// Reject duplicate owner public keys before mutating contract state.
	seenOwners := make(map[string]bool, ownerCount)
	offset := uint32(8)
	for i := uint32(0); i < ownerCount; i++ {
		pkStr := string(payload[offset : offset+1952])
		if seenOwners[pkStr] {
			return -4 // Duplicate owner public key
		}
		seenOwners[pkStr] = true
		offset += 1952
	}

	// Write threshold and owner count to state (missing KeyNonce defaults to 0).
	WriteState(KeyThreshold, payload[0:4])
	WriteState(KeyOwners, payload[4:8])

	// Write each distinct owner's public key
	offset = uint32(8)
	for i := uint32(0); i < ownerCount; i++ {
		pubKey := payload[offset : offset+1952]
		WriteState(ownerKey(i), pubKey)
		offset += 1952
	}

	return 0
}

// ExecuteTransfer verifies threshold signatures, binds execution to monotonic nonce,
// chain ID, and contract ID against replay attacks, and executes the transfer.
// Payload format: [to_address 32 bytes] [amount uint64] [num_signatures uint32] [sig1 3309 bytes] ...
func ExecuteTransfer(payloadPtr, payloadLen uint32) int32 {
	payload := PtrToBytes(payloadPtr, payloadLen)
	if len(payload) < 44 {
		return -1
	}

	toAddr := payload[0:32]
	amount := binary.BigEndian.Uint64(payload[32:40])
	numSigs := binary.BigEndian.Uint32(payload[40:44])

	expectedLen := uint64(44) + (uint64(numSigs) * 3309) // 3309 is ML-DSA-65 signature size
	if uint64(len(payload)) != expectedLen {
		return -2
	}

	// Read threshold
	threshBytes, err := ReadState(KeyThreshold, 4)
	if err != nil || len(threshBytes) < 4 {
		return -3
	}
	threshold := binary.BigEndian.Uint32(threshBytes)
	if threshold == 0 || numSigs < threshold {
		return -4 // Not enough signatures or uninitialized threshold
	}

	// Read owner count
	ownerCountBytes, err := ReadState(KeyOwners, 4)
	if err != nil || len(ownerCountBytes) < 4 {
		return -5
	}
	ownerCount := binary.BigEndian.Uint32(ownerCountBytes)
	if ownerCount == 0 || threshold > ownerCount {
		return -5
	}

	// Enforce reentrancy mutex before touching any signature or state hooks.
	lockBytes, lockErr := ReadState(KeyLocked, 1)
	if lockErr != nil {
		return -10
	}
	if len(lockBytes) == 1 && lockBytes[0] == 1 {
		return -10 // Reentrant call blocked
	}

	// Bind domain, optional chain/contract identifiers, and monotonic nonce into msgToSign (fail closed on read errors).
	var chainID [8]byte
	if b, readErr := ReadState(KeyChainID, 8); readErr != nil {
		return -8
	} else if len(b) == 8 {
		copy(chainID[:], b)
	}
	var contractID [32]byte
	if b, readErr := ReadState(KeyContractID, 32); readErr != nil {
		return -8
	} else if len(b) == 32 {
		copy(contractID[:], b)
	}
	var nonce uint64
	if b, readErr := ReadState(KeyNonce, 8); readErr != nil {
		return -8
	} else if len(b) == 8 {
		nonce = binary.BigEndian.Uint64(b)
	}
	if nonce == math.MaxUint64 {
		return -9 // Nonce exhausted
	}

	msgToSign := make([]byte, 0, 19+8+32+8+32+8)
	msgToSign = append(msgToSign, []byte("OENEXA_MULTISIG_V1:")...)
	msgToSign = append(msgToSign, chainID[:]...)
	msgToSign = append(msgToSign, contractID[:]...)
	var nonceBuf [8]byte
	binary.BigEndian.PutUint64(nonceBuf[:], nonce)
	msgToSign = append(msgToSign, nonceBuf[:]...)
	msgToSign = append(msgToSign, toAddr...)
	msgToSign = append(msgToSign, payload[32:40]...)

	// Reject any already-executed immutable payload digest for this (chain, contract) even before verifying signatures.
	sKey := spentKey(msgToSign[:19+8+32], payload)
	spentBytes, spentErr := ReadState(sKey, spentSentinelLen)
	if spentErr != nil {
		return -8
	}
	if bytes.Equal(spentBytes, spentSentinel) {
		return -8 // Replayed transfer
	}

	// Verify signatures against distinct owner public keys (prevent duplicate-owner key replay).
	validSigs := uint32(0)
	sigOffset := uint32(44)
	usedOwners := make(map[string]bool, ownerCount)

	for s := uint32(0); s < numSigs; s++ {
		sig := payload[sigOffset : sigOffset+3309]

		for o := uint32(0); o < ownerCount; o++ {
			pubKey, pkErr := ReadState(ownerKey(o), 1952)
			if pkErr != nil || len(pubKey) != 1952 {
				continue
			}
			pkStr := string(pubKey)
			if usedOwners[pkStr] {
				continue
			}
			if VerifySig(pubKey, msgToSign, sig) {
				usedOwners[pkStr] = true
				validSigs++
				break
			}
		}
		sigOffset += 3309
	}

	if validSigs < threshold {
		return -6 // Signature verification failed
	}

	WriteState(KeyLocked, []byte{1})
	success := DoTransfer(toAddr, amount)
	WriteState(KeyLocked, []byte{0})
	if !success {
		return -7
	}

	// Mark digest spent and advance monotonic nonce cleanly.
	WriteState(sKey, spentSentinel)
	var nextNonce [8]byte
	binary.BigEndian.PutUint64(nextNonce[:], nonce+1)
	WriteState(KeyNonce, nextNonce[:])

	return 0
}

// --- Host Binding Hooks (Fail Closed Unless Wired by Runtime) ---

var PtrToBytes = func(ptr, l uint32) []byte {
	return make([]byte, l)
}

var WriteState = func(key, val []byte) {
}

var ReadState = func(key []byte, maxLen uint32) ([]byte, error) {
	return nil, errors.New("multisig host ReadState not attached")
}

// VerifySig fails closed unless the VM host attaches an ML-DSA-65 verifier.
var VerifySig = func(pubKey, msg, sig []byte) bool {
	return false
}

// DoTransfer fails closed unless the VM host attaches a state transfer hook.
var DoTransfer = func(to []byte, amount uint64) bool {
	return false
}
