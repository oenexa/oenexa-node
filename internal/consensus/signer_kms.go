package consensus

import (
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// KMSSigner integrates remote Cloud KMS / HSM hardware signing while maintaining
// local anti-slashing invariants.
type KMSSigner struct {
	guard  *LocalSigner
	keyURI string
	signFn func(payload []byte) ([]byte, error)
}

// NewKMSSigner wraps a remote signing function with an anti-slashing guard.
func NewKMSSigner(
	addr [crypto.AddressSize]byte,
	pubKey []byte,
	keyURI string,
	remoteSignFn func(payload []byte) ([]byte, error),
) *KMSSigner {
	return &KMSSigner{
		guard:  NewLocalSigner(addr, pubKey, nil),
		keyURI: keyURI,
		signFn: remoteSignFn,
	}
}

// OpenPersistentKMSSigner creates a KMS/HSM signer backed by an fsync-persisted high-water mark file.
func OpenPersistentKMSSigner(
	addr [crypto.AddressSize]byte,
	pubKey []byte,
	keyURI string,
	hwmPath string,
	remoteSignFn func(payload []byte) ([]byte, error),
) (*KMSSigner, error) {
	if remoteSignFn == nil {
		return nil, errors.New("kms signer remote function cannot be nil")
	}
	guard, err := OpenPersistentLocalSigner(addr, pubKey, nil, hwmPath)
	if err != nil {
		return nil, err
	}
	return &KMSSigner{
		guard:  guard,
		keyURI: keyURI,
		signFn: remoteSignFn,
	}, nil
}

func (k *KMSSigner) Address() [crypto.AddressSize]byte {
	return k.guard.Address()
}

func (k *KMSSigner) PublicKey() []byte {
	return k.guard.PublicKey()
}

func (k *KMSSigner) KeyURI() string {
	return k.keyURI
}

func (k *KMSSigner) SignVote(v *Vote) error {
	return k.guard.signVoteWithFn(v, func(payload []byte) ([]byte, error) {
		sig, err := k.signFn(payload)
		if err != nil {
			return nil, fmt.Errorf("remote kms sign vote: %w", err)
		}
		return sig, nil
	})
}

func (k *KMSSigner) SignBlock(blk *core.Block) error {
	return k.guard.signBlockWithFn(blk, func(payload []byte) ([]byte, error) {
		sig, err := k.signFn(payload)
		if err != nil {
			return nil, fmt.Errorf("remote kms sign block: %w", err)
		}
		return sig, nil
	})
}
