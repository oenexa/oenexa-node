package p2p

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha3"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"sync"

	"github.com/cloudflare/circl/kem/mlkem/mlkem768"
	"github.com/oenexa/oenexa/internal/crypto"
	"golang.org/x/crypto/hkdf"
)

const (
	// HybridHandshakeProtocol identifies the domain-separated X25519 + ML-KEM-768 + ML-DSA-65 P2P protocol.
	HybridHandshakeProtocol = "OENEXA:P2P:HYBRID_X25519_MLKEM768:v1"
	hybridSessionInfo       = "OENEXA_P2P_HYBRID_SESSION_KEY_V1"
	hybridNonceBytes        = 32
	aes256KeyBytes          = 32
	gcmNonceBytes           = 12
)

var p2pKemScheme = mlkem768.Scheme()

// HybridHandshakeInit is sent by the initiating peer with ephemeral X25519 + ML-KEM-768 public keys
// authenticated by its long-term ML-DSA-65 node identity.
type HybridHandshakeInit struct {
	Protocol          string
	InitiatorNodeID   [crypto.AddressSize]byte
	InitiatorPubKey   []byte
	EphemeralX25519   []byte
	EphemeralMLKEM768 []byte
	Nonce             [hybridNonceBytes]byte
	Signature         []byte
}

// HybridHandshakeResp is returned by the responding peer with its ephemeral X25519 public key
// and ML-KEM-768 ciphertext authenticated by its ML-DSA-65 identity.
type HybridHandshakeResp struct {
	Protocol        string
	ResponderNodeID [crypto.AddressSize]byte
	ResponderPubKey []byte
	EphemeralX25519 []byte
	MLKEMCiphertext []byte
	Nonce           [hybridNonceBytes]byte
	Signature       []byte
}

// HybridInitiatorState holds ephemeral secret material until the responder completes the handshake.
type HybridInitiatorState struct {
	identity     *Identity
	initMsg      *HybridHandshakeInit
	x25519Priv   *ecdh.PrivateKey
	mlKemPrivRaw []byte
}

// HybridSession provides authenticated, quantum-safe bidirectional AES-256-GCM transport encryption.
type HybridSession struct {
	LocalNodeID  [crypto.AddressSize]byte
	RemoteNodeID [crypto.AddressSize]byte
	txAEAD       cipher.AEAD
	rxAEAD       cipher.AEAD
	txMu         sync.Mutex
	rxMu         sync.Mutex
	txSeq        uint64
	rxSeq        uint64
}

func initTranscriptBytes(msg *HybridHandshakeInit) []byte {
	h := sha3.New256()
	_, _ = h.Write([]byte(msg.Protocol))
	_, _ = h.Write(msg.InitiatorNodeID[:])
	_, _ = h.Write(msg.EphemeralX25519)
	_, _ = h.Write(msg.EphemeralMLKEM768)
	_, _ = h.Write(msg.Nonce[:])
	return h.Sum(nil)
}

func respTranscriptBytes(initMsg *HybridHandshakeInit, respMsg *HybridHandshakeResp) []byte {
	h := sha3.New256()
	_, _ = h.Write([]byte(respMsg.Protocol))
	_, _ = h.Write(initMsg.InitiatorNodeID[:])
	_, _ = h.Write(respMsg.ResponderNodeID[:])
	_, _ = h.Write(initMsg.Nonce[:])
	_, _ = h.Write(respMsg.Nonce[:])
	_, _ = h.Write(initMsg.EphemeralX25519)
	_, _ = h.Write(respMsg.EphemeralX25519)
	_, _ = h.Write(initMsg.EphemeralMLKEM768)
	_, _ = h.Write(respMsg.MLKEMCiphertext)
	return h.Sum(nil)
}

// StartHybridHandshake creates an ephemeral X25519 + ML-KEM-768 initiator message signed with ML-DSA-65.
func StartHybridHandshake(local *Identity) (*HybridInitiatorState, *HybridHandshakeInit, error) {
	if local == nil || len(local.PublicKey) != crypto.PublicKeySize || len(local.PrivateKey) == 0 {
		return nil, nil, errors.New("valid ML-DSA-65 node identity is required")
	}

	xPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate X25519 key: %w", err)
	}

	kemPub, kemPriv, err := p2pKemScheme.GenerateKeyPair()
	if err != nil {
		return nil, nil, fmt.Errorf("generate ML-KEM-768 keypair: %w", err)
	}
	kemPubBytes, err := kemPub.MarshalBinary()
	if err != nil {
		return nil, nil, fmt.Errorf("marshal ML-KEM-768 public key: %w", err)
	}
	kemPrivBytes, err := kemPriv.MarshalBinary()
	if err != nil {
		return nil, nil, fmt.Errorf("marshal ML-KEM-768 private key: %w", err)
	}

	var nonce [hybridNonceBytes]byte
	if _, err := io.ReadFull(rand.Reader, nonce[:]); err != nil {
		return nil, nil, fmt.Errorf("read handshake nonce: %w", err)
	}

	pubCopy := make([]byte, len(local.PublicKey))
	copy(pubCopy, local.PublicKey)

	msg := &HybridHandshakeInit{
		Protocol:          HybridHandshakeProtocol,
		InitiatorNodeID:   local.NodeID,
		InitiatorPubKey:   pubCopy,
		EphemeralX25519:   xPriv.PublicKey().Bytes(),
		EphemeralMLKEM768: kemPubBytes,
		Nonce:             nonce,
	}
	sig, err := crypto.Sign(local.PrivateKey, initTranscriptBytes(msg))
	if err != nil {
		return nil, nil, fmt.Errorf("sign hybrid handshake init: %w", err)
	}
	msg.Signature = sig

	state := &HybridInitiatorState{
		identity:     local,
		initMsg:      msg,
		x25519Priv:   xPriv,
		mlKemPrivRaw: kemPrivBytes,
	}
	return state, msg, nil
}

// RespondHybridHandshake verifies the initiator's ML-DSA-65 identity, encapsulates a hybrid
// X25519 + ML-KEM-768 shared secret, and returns the signed response alongside the active session.
func RespondHybridHandshake(local *Identity, initMsg *HybridHandshakeInit) (*HybridHandshakeResp, *HybridSession, error) {
	if local == nil || len(local.PublicKey) != crypto.PublicKeySize || len(local.PrivateKey) == 0 {
		return nil, nil, errors.New("valid responder ML-DSA-65 node identity is required")
	}
	if initMsg == nil || initMsg.Protocol != HybridHandshakeProtocol {
		return nil, nil, errors.New("unsupported hybrid handshake protocol")
	}
	derivedInitID := crypto.DeriveAddress(initMsg.InitiatorPubKey)
	if subtle.ConstantTimeCompare(derivedInitID[:], initMsg.InitiatorNodeID[:]) != 1 {
		return nil, nil, errors.New("initiator NodeID does not match ML-DSA-65 public key")
	}
	validSig, err := crypto.Verify(initMsg.InitiatorPubKey, initTranscriptBytes(initMsg), initMsg.Signature)
	if err != nil || !validSig {
		return nil, nil, errors.New("initiator ML-DSA-65 handshake signature invalid")
	}

	remoteXPub, err := ecdh.X25519().NewPublicKey(initMsg.EphemeralX25519)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid initiator X25519 key: %w", err)
	}
	localXPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate responder X25519 key: %w", err)
	}
	xShared, err := localXPriv.ECDH(remoteXPub)
	if err != nil {
		return nil, nil, fmt.Errorf("X25519 key agreement failed: %w", err)
	}

	remoteKemPub, err := p2pKemScheme.UnmarshalBinaryPublicKey(initMsg.EphemeralMLKEM768)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid initiator ML-KEM-768 public key: %w", err)
	}
	kemCt, kemShared, err := p2pKemScheme.Encapsulate(remoteKemPub)
	if err != nil {
		return nil, nil, fmt.Errorf("ML-KEM-768 encapsulate failed: %w", err)
	}

	var respNonce [hybridNonceBytes]byte
	if _, err := io.ReadFull(rand.Reader, respNonce[:]); err != nil {
		return nil, nil, fmt.Errorf("read responder nonce: %w", err)
	}

	pubCopy := make([]byte, len(local.PublicKey))
	copy(pubCopy, local.PublicKey)

	respMsg := &HybridHandshakeResp{
		Protocol:        HybridHandshakeProtocol,
		ResponderNodeID: local.NodeID,
		ResponderPubKey: pubCopy,
		EphemeralX25519: localXPriv.PublicKey().Bytes(),
		MLKEMCiphertext: kemCt,
		Nonce:           respNonce,
	}
	transcript := respTranscriptBytes(initMsg, respMsg)
	sig, err := crypto.Sign(local.PrivateKey, transcript)
	if err != nil {
		return nil, nil, fmt.Errorf("sign hybrid handshake response: %w", err)
	}
	respMsg.Signature = sig

	// Responder: rx = init->resp key, tx = resp->init key
	session, err := deriveHybridSession(local.NodeID, initMsg.InitiatorNodeID, xShared, kemShared, transcript, false)
	if err != nil {
		return nil, nil, err
	}
	return respMsg, session, nil
}

// FinishHybridHandshake verifies the responder's ML-DSA-65 signature, decapsulates ML-KEM-768,
// and establishes the matching bidirectional AES-256-GCM session.
func (s *HybridInitiatorState) FinishHybridHandshake(respMsg *HybridHandshakeResp) (*HybridSession, error) {
	if s == nil || respMsg == nil || respMsg.Protocol != HybridHandshakeProtocol {
		return nil, errors.New("invalid hybrid handshake response")
	}
	derivedRespID := crypto.DeriveAddress(respMsg.ResponderPubKey)
	if subtle.ConstantTimeCompare(derivedRespID[:], respMsg.ResponderNodeID[:]) != 1 {
		return nil, errors.New("responder NodeID does not match ML-DSA-65 public key")
	}
	transcript := respTranscriptBytes(s.initMsg, respMsg)
	validSig, err := crypto.Verify(respMsg.ResponderPubKey, transcript, respMsg.Signature)
	if err != nil || !validSig {
		return nil, errors.New("responder ML-DSA-65 handshake signature invalid")
	}

	remoteXPub, err := ecdh.X25519().NewPublicKey(respMsg.EphemeralX25519)
	if err != nil {
		return nil, fmt.Errorf("invalid responder X25519 key: %w", err)
	}
	xShared, err := s.x25519Priv.ECDH(remoteXPub)
	if err != nil {
		return nil, fmt.Errorf("initiator X25519 agreement failed: %w", err)
	}

	kemPriv, err := p2pKemScheme.UnmarshalBinaryPrivateKey(s.mlKemPrivRaw)
	if err != nil {
		return nil, fmt.Errorf("unmarshal ML-KEM-768 private key: %w", err)
	}
	kemShared, err := p2pKemScheme.Decapsulate(kemPriv, respMsg.MLKEMCiphertext)
	if err != nil {
		return nil, fmt.Errorf("ML-KEM-768 decapsulate failed: %w", err)
	}

	// Zeroize ephemeral ML-KEM private key bytes after decapsulation
	for i := range s.mlKemPrivRaw {
		s.mlKemPrivRaw[i] = 0
	}

	return deriveHybridSession(s.identity.NodeID, respMsg.ResponderNodeID, xShared, kemShared, transcript, true)
}

func deriveHybridSession(
	localID, remoteID [crypto.AddressSize]byte,
	xShared, kemShared, transcript []byte,
	isInitiator bool,
) (*HybridSession, error) {
	ikm := make([]byte, 0, len(xShared)+len(kemShared))
	ikm = append(ikm, xShared...)
	ikm = append(ikm, kemShared...)

	r := hkdf.New(func() hash.Hash { return sha3.New256() }, ikm, transcript, []byte(hybridSessionInfo))
	keyA := make([]byte, aes256KeyBytes) // initiator -> responder
	keyB := make([]byte, aes256KeyBytes) // responder -> initiator
	if _, err := io.ReadFull(r, keyA); err != nil {
		return nil, fmt.Errorf("derive keyA: %w", err)
	}
	if _, err := io.ReadFull(r, keyB); err != nil {
		return nil, fmt.Errorf("derive keyB: %w", err)
	}

	txKey, rxKey := keyB, keyA
	if isInitiator {
		txKey, rxKey = keyA, keyB
	}

	txBlock, err := aes.NewCipher(txKey)
	if err != nil {
		return nil, err
	}
	txAEAD, err := cipher.NewGCM(txBlock)
	if err != nil {
		return nil, err
	}
	rxBlock, err := aes.NewCipher(rxKey)
	if err != nil {
		return nil, err
	}
	rxAEAD, err := cipher.NewGCM(rxBlock)
	if err != nil {
		return nil, err
	}

	return &HybridSession{
		LocalNodeID:  localID,
		RemoteNodeID: remoteID,
		txAEAD:       txAEAD,
		rxAEAD:       rxAEAD,
	}, nil
}

func seqNonce(seq uint64) []byte {
	var nonce [gcmNonceBytes]byte
	binary.BigEndian.PutUint64(nonce[4:], seq)
	return nonce[:]
}

// Seal encrypts and authenticates a P2P frame with monotonic sequence-number nonce.
func (s *HybridSession) Seal(plaintext, aad []byte) []byte {
	s.txMu.Lock()
	seq := s.txSeq
	s.txSeq++
	s.txMu.Unlock()
	return s.txAEAD.Seal(nil, seqNonce(seq), plaintext, aad)
}

// Open decrypts and authenticates an inbound P2P frame in order.
func (s *HybridSession) Open(ciphertext, aad []byte) ([]byte, error) {
	s.rxMu.Lock()
	seq := s.rxSeq
	s.rxSeq++
	s.rxMu.Unlock()
	return s.rxAEAD.Open(nil, seqNonce(seq), ciphertext, aad)
}
