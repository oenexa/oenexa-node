package sdk

import (
	"errors"
	"fmt"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// Keypair holds an offline NIST FIPS 204 ML-DSA-65 signing identity and derived address.
type Keypair struct {
	wallet *crypto.Wallet
}

// GenerateKeypair creates a fresh CSPRNG-backed ML-DSA-65 keypair.
func GenerateKeypair() (*Keypair, error) {
	w, err := crypto.NewWallet()
	if err != nil {
		return nil, err
	}
	return &Keypair{wallet: w}, nil
}

// KeypairFromSeed deterministically derives an ML-DSA-65 keypair from a 32-byte seed.
func KeypairFromSeed(seed []byte) (*Keypair, error) {
	w, err := crypto.WalletFromSeed(seed)
	if err != nil {
		return nil, err
	}
	return &Keypair{wallet: w}, nil
}

// KeypairFromPrivateKey restores a Keypair from a 4032-byte ML-DSA-65 private key.
func KeypairFromPrivateKey(privKey []byte) (*Keypair, error) {
	w, err := crypto.WalletFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}
	return &Keypair{wallet: w}, nil
}

// DeriveAddress computes the 32-byte SHA-3-256 sovereign address for a 1952-byte ML-DSA-65 public key.
func DeriveAddress(pubKey []byte) (Address, error) {
	if len(pubKey) != PublicKeySize {
		return Address{}, fmt.Errorf("sdk: invalid ML-DSA-65 public key length %d (want %d)", len(pubKey), PublicKeySize)
	}
	return Address(crypto.DeriveAddress(pubKey)), nil
}

// Address returns the sovereign 32-byte address derived from the keypair's public key.
func (k *Keypair) Address() Address {
	if k == nil || k.wallet == nil {
		return Address{}
	}
	return Address(k.wallet.Address)
}

// PublicKey returns a defensive copy of the 1952-byte ML-DSA-65 public key.
func (k *Keypair) PublicKey() []byte {
	if k == nil || k.wallet == nil {
		return nil
	}
	out := make([]byte, len(k.wallet.PublicKey))
	copy(out, k.wallet.PublicKey)
	return out
}

// Zeroize overwrites the private key material held in memory.
func (k *Keypair) Zeroize() {
	if k != nil && k.wallet != nil {
		k.wallet.Zeroize()
	}
}

// Transaction is the public, stable ONX Chain transaction representation.
type Transaction struct {
	Version   uint8
	ChainID   uint64
	Type      uint8
	Nonce     uint64
	From      Address
	To        Address
	Amount    uint64
	GasLimit  uint64
	GasPrice  uint64
	Timestamp int64
	Data      []byte
	PublicKey []byte
	Signature []byte
	Hash      Hash
}

// NewTransfer constructs an unsigned native ONXC transfer transaction.
func NewTransfer(chainID uint64, from, to Address, nonce, amount, gasPrice uint64) *Transaction {
	if chainID == 0 {
		chainID = MainnetChainID
	}
	return &Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   chainID,
		Type:      TxTypeTransfer,
		Nonce:     nonce,
		From:      from,
		To:        to,
		Amount:    amount,
		GasLimit:  DefaultGasTransfer,
		GasPrice:  gasPrice,
		Timestamp: time.Now().UnixNano(),
	}
}

func (tx *Transaction) toCore() *core.Transaction {
	if tx == nil {
		return nil
	}
	return &core.Transaction{
		Version:   tx.Version,
		ChainID:   tx.ChainID,
		Type:      core.TxType(tx.Type),
		Nonce:     tx.Nonce,
		From:      [crypto.AddressSize]byte(tx.From),
		To:        [crypto.AddressSize]byte(tx.To),
		Amount:    tx.Amount,
		GasLimit:  tx.GasLimit,
		GasPrice:  tx.GasPrice,
		Timestamp: tx.Timestamp,
		Data:      append([]byte(nil), tx.Data...),
		PublicKey: append([]byte(nil), tx.PublicKey...),
		Signature: append([]byte(nil), tx.Signature...),
		Hash:      [crypto.HashSize]byte(tx.Hash),
	}
}

func fromCore(c *core.Transaction) *Transaction {
	if c == nil {
		return nil
	}
	return &Transaction{
		Version:   c.Version,
		ChainID:   c.ChainID,
		Type:      uint8(c.Type),
		Nonce:     c.Nonce,
		From:      Address(c.From),
		To:        Address(c.To),
		Amount:    c.Amount,
		GasLimit:  c.GasLimit,
		GasPrice:  c.GasPrice,
		Timestamp: c.Timestamp,
		Data:      append([]byte(nil), c.Data...),
		PublicKey: append([]byte(nil), c.PublicKey...),
		Signature: append([]byte(nil), c.Signature...),
		Hash:      Hash(c.Hash),
	}
}

// SigningPayload returns the exact canonical byte payload signed by ML-DSA-65.
func (tx *Transaction) SigningPayload() []byte {
	if tx == nil {
		return nil
	}
	return tx.toCore().SigningPayload()
}

// ComputeHash returns the canonical SHA-3-256 transaction hash (SigningPayload || Signature).
func (tx *Transaction) ComputeHash() Hash {
	if tx == nil {
		return Hash{}
	}
	return Hash(tx.toCore().ComputeHash())
}

// Sign signs tx offline using kp's ML-DSA-65 private key, populates PublicKey, From, Signature, and Hash.
func (tx *Transaction) Sign(kp *Keypair) error {
	if tx == nil {
		return errors.New("sdk: nil transaction")
	}
	if kp == nil || kp.wallet == nil || len(kp.wallet.PrivateKey) != PrivateKeySize {
		return errors.New("sdk: invalid or zeroized keypair")
	}
	tx.From = Address(kp.wallet.Address)
	tx.PublicKey = kp.PublicKey()
	c := tx.toCore()
	if err := c.Sign(kp.wallet.PrivateKey); err != nil {
		return err
	}
	tx.Signature = append([]byte(nil), c.Signature...)
	tx.Hash = Hash(c.Hash)
	return nil
}

// Verify validates tx's stateless invariants, ChainID, address binding, and ML-DSA-65 signature.
func (tx *Transaction) Verify(expectedChainID uint64) error {
	if tx == nil {
		return errors.New("sdk: nil transaction")
	}
	if expectedChainID == 0 {
		expectedChainID = MainnetChainID
	}
	return tx.toCore().ValidateForChain(expectedChainID)
}

// EncodeBinary serializes tx into the canonical cross-language ONXTX01 binary format.
func (tx *Transaction) EncodeBinary() ([]byte, error) {
	if tx == nil {
		return nil, errors.New("sdk: nil transaction")
	}
	return tx.toCore().EncodeCanonicalBinary()
}

// DecodeTransaction decodes a canonical ONXTX01 (or legacy Go gob) binary transaction.
func DecodeTransaction(raw []byte) (*Transaction, error) {
	c, err := core.DecodeRawTransaction(raw)
	if err != nil {
		return nil, err
	}
	return fromCore(c), nil
}
