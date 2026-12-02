package shielded

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"testing"
)

func TestNote_Lifecycle(t *testing.T) {
	// 1. Empty recipient PK error
	_, err := NewNote(nil, 100, []byte("memo"))
	if err == nil {
		t.Fatal("expected error for empty recipient PK")
	}

	// 2. Valid creation
	pk := []byte("dummy-ml-dsa-pk")
	note, err := NewNote(pk, 5000, []byte("invoice-101"))
	if err != nil {
		t.Fatalf("NewNote failed: %v", err)
	}
	if note.Value != 5000 {
		t.Errorf("expected value 5000, got %d", note.Value)
	}

	// 3. Commitment deterministic
	cm1 := note.Commitment()
	cm2 := note.Commitment()
	if cm1 != cm2 {
		t.Fatal("note commitment is not deterministic")
	}

	// 4. Serialization roundtrip
	data := note.Serialize()
	deserialized, err := DeserializeNote(data)
	if err != nil {
		t.Fatalf("DeserializeNote failed: %v", err)
	}
	if deserialized.Value != note.Value || deserialized.Commitment() != note.Commitment() {
		t.Fatal("deserialized note mismatch")
	}

	// 5. Corrupt deserialization
	_, err = DeserializeNote([]byte("too-short"))
	if err == nil {
		t.Fatal("expected error on short note bytes")
	}
	// Truncated at various points
	_, err = DeserializeNote(data[:8+32+32+2])
	if err == nil {
		t.Fatal("expected error on truncated note bytes")
	}

	// Truncated recipient PK
	var truncatedBuf [80]byte
	binary.BigEndian.PutUint32(truncatedBuf[72:76], 10)
	_, err = DeserializeNote(truncatedBuf[:])
	if err == nil {
		t.Fatal("expected error on truncated recipient PK")
	}

	// Truncated memo
	var truncatedMemoBuf [80]byte
	binary.BigEndian.PutUint32(truncatedMemoBuf[72:76], 0)
	binary.BigEndian.PutUint32(truncatedMemoBuf[76:80], 10)
	_, err = DeserializeNote(truncatedMemoBuf[:])
	if err == nil {
		t.Fatal("expected error on truncated memo")
	}
}

func TestNote_EncryptionRoundtrip(t *testing.T) {
	pub, priv, err := kemScheme.GenerateKeyPair()
	if err != nil {
		t.Fatalf("kem GenerateKeyPair: %v", err)
	}
	pubBytes, _ := pub.MarshalBinary()
	privBytes, _ := priv.MarshalBinary()

	note, _ := NewNote([]byte("recipient-pk"), 10_000, []byte("confidential"))

	// 1. Valid Encrypt and Decrypt
	enc, err := note.Encrypt(pubBytes)
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}

	decNote, err := Decrypt(enc, privBytes)
	if err != nil {
		t.Fatalf("Decrypt failed: %v", err)
	}
	if decNote.Value != note.Value || decNote.Commitment() != note.Commitment() {
		t.Fatal("decrypted note does not match original")
	}

	// 2. Encrypt with invalid KEM pubkey
	_, err = note.Encrypt([]byte("invalid-kem-pubkey"))
	if err == nil {
		t.Fatal("expected error encrypting with invalid pubkey")
	}

	// 2b. Encrypt with failing randReader for nonce
	origRandReader := randReader
	randReader = &failingRandReader{failAfter: 0}
	_, err = note.Encrypt(pubBytes)
	randReader = origRandReader
	if err == nil {
		t.Fatal("expected error when randReader fails in Encrypt")
	}

	// 3. Decrypt with invalid short data
	_, err = Decrypt([]byte{0, 1}, privBytes)
	if err == nil {
		t.Fatal("expected error decrypting short data")
	}

	// 4. Decrypt with corrupted length
	badLen := []byte{0xFF, 0xFF, 0, 0, 1, 2, 3}
	_, err = Decrypt(badLen, privBytes)
	if err == nil {
		t.Fatal("expected error decrypting corrupted length")
	}

	// 5. Decrypt with invalid KEM privkey
	_, err = Decrypt(enc, []byte("bad-priv-key"))
	if err == nil {
		t.Fatal("expected error decrypting with bad private key")
	}

	// 5b. Decrypt with invalid ciphertext length that causes KEM decapsulate error
	badCT := make([]byte, 4+10+12+16)
	binary.BigEndian.PutUint32(badCT[:4], 10)
	_, err = Decrypt(badCT, privBytes)
	if err == nil {
		t.Fatal("expected error when KEM decapsulate fails")
	}

	// 6. Decrypt with wrong key (GCM authentication failure)
	_, otherPriv, _ := kemScheme.GenerateKeyPair()
	otherPrivBytes, _ := otherPriv.MarshalBinary()
	_, err = Decrypt(enc, otherPrivBytes)
	if err == nil {
		t.Fatal("expected error decrypting with wrong key")
	}

	// 7. Decrypt corrupted ciphertext bytes (GCM authentication failure)
	corruptEnc := make([]byte, len(enc))
	copy(corruptEnc, enc)
	corruptEnc[len(corruptEnc)-1] ^= 0xFF
	_, err = Decrypt(corruptEnc, privBytes)
	if err == nil {
		t.Fatal("expected error on corrupted ciphertext bytes")
	}

	// 8. Decrypt payload where decrypted plaintext is invalid Note
	pubKEM, _ := kemScheme.UnmarshalBinaryPublicKey(pubBytes)
	ct, ss, _ := kemScheme.Encapsulate(pubKEM)
	block, _ := aes.NewCipher(ss[:32])
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, 12)
	badPlaintextCiphertext := gcm.Seal(nil, nonce, []byte("too short"), nil)
	var badPlaintextPayload bytes.Buffer
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], uint32(len(ct)))
	badPlaintextPayload.Write(b4[:])
	badPlaintextPayload.Write(ct)
	badPlaintextPayload.Write(nonce)
	badPlaintextPayload.Write(badPlaintextCiphertext)
	_, err = Decrypt(badPlaintextPayload.Bytes(), privBytes)
	if err == nil {
		t.Fatal("expected error when decrypted plaintext cannot be deserialized as a note")
	}
}

func TestNullifier_Operations(t *testing.T) {
	sk := []byte("secret-key")
	var rho, cm [32]byte
	rho[0] = 1
	cm[0] = 2

	nf1 := ComputeNullifier(sk, rho, cm)
	nf2 := ComputeNullifier(sk, rho, cm)
	if nf1 != nf2 {
		t.Fatal("nullifier not deterministic")
	}

	ns := NewNullifierSet()
	if ns.Has(nf1) {
		t.Fatal("unspent nullifier marked as spent")
	}
	if err := ns.Add(nf1); err != nil {
		t.Fatalf("Add failed: %v", err)
	}
	if !ns.Has(nf1) {
		t.Fatal("spent nullifier not found")
	}
	if ns.Len() != 1 {
		t.Errorf("expected count 1, got %d", ns.Len())
	}

	// Double-spend rejection
	err := ns.Add(nf1)
	if err == nil {
		t.Fatal("expected error on double-spend Add")
	}

	// Clone
	c := ns.Clone()
	if !c.Has(nf1) || c.Len() != 1 {
		t.Fatal("clone mismatch")
	}
}
