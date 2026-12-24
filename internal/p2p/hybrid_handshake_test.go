package p2p

import (
	"bytes"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestHybridP2PHandshake_GivenTwoMlDsa65Nodes_WhenExchangingX25519AndMlKem768_ThenEstablishesEncryptedSession(t *testing.T) {
	// Given: two validator nodes with distinct ML-DSA-65 identities
	w1, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet 1 failed: %v", err)
	}
	w2, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet 2 failed: %v", err)
	}
	nodeA := NewIdentity(w1.PublicKey, w1.PrivateKey, "/ip4/127.0.0.1/tcp/9001")
	nodeB := NewIdentity(w2.PublicKey, w2.PrivateKey, "/ip4/127.0.0.1/tcp/9002")

	// When: hybrid X25519 + ML-KEM-768 handshake completes
	initState, initMsg, err := StartHybridHandshake(nodeA)
	if err != nil {
		t.Fatalf("StartHybridHandshake failed: %v", err)
	}
	respMsg, sessionB, err := RespondHybridHandshake(nodeB, initMsg)
	if err != nil {
		t.Fatalf("RespondHybridHandshake failed: %v", err)
	}
	sessionA, err := initState.FinishHybridHandshake(respMsg)
	if err != nil {
		t.Fatalf("FinishHybridHandshake failed: %v", err)
	}

	// Then: bidirectional AES-256-GCM encryption/decryption succeeds
	msgAtoB := []byte("block-proposal-height-100001")
	ct1 := sessionA.Seal(msgAtoB, []byte("gossip"))
	pt1, err := sessionB.Open(ct1, []byte("gossip"))
	if err != nil || !bytes.Equal(pt1, msgAtoB) {
		t.Fatalf("Expected A->B decryption to match, err=%v", err)
	}

	msgBtoA := []byte("bft-prevote-quorum-ack")
	ct2 := sessionB.Seal(msgBtoA, []byte("consensus"))
	pt2, err := sessionA.Open(ct2, []byte("consensus"))
	if err != nil || !bytes.Equal(pt2, msgBtoA) {
		t.Fatalf("Expected B->A decryption to match, err=%v", err)
	}

	// Tampered AAD must fail authentication
	ct3 := sessionA.Seal([]byte("tx"), []byte("mempool"))
	if _, err := sessionB.Open(ct3, []byte("wrong-aad")); err == nil {
		t.Fatal("Expected tampered AAD to fail GCM authentication")
	}
}

func TestHybridP2PHandshake_GivenTamperedSignatureOrNodeID_WhenVerified_ThenRejectsFailClosed(t *testing.T) {
	// Given
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	nodeA := NewIdentity(w1.PublicKey, w1.PrivateKey, "/ip4/127.0.0.1/tcp/9001")
	nodeB := NewIdentity(w2.PublicKey, w2.PrivateKey, "/ip4/127.0.0.1/tcp/9002")

	_, initMsg, err := StartHybridHandshake(nodeA)
	if err != nil {
		t.Fatalf("StartHybridHandshake failed: %v", err)
	}

	// Tamper ML-DSA-65 signature
	tampered := *initMsg
	tampered.Signature = append([]byte(nil), initMsg.Signature...)
	tampered.Signature[0] ^= 0xFF
	if _, _, err := RespondHybridHandshake(nodeB, &tampered); err == nil {
		t.Fatal("Expected tampered initiator signature to fail")
	}

	// Spoof NodeID
	spoofed := *initMsg
	spoofed.InitiatorNodeID[0] ^= 0x01
	if _, _, err := RespondHybridHandshake(nodeB, &spoofed); err == nil {
		t.Fatal("Expected spoofed NodeID to fail")
	}
}
