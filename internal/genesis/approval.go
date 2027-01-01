package genesis

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	minSigners = 2
	maxSigners = 16
)

// Approval binds the exact on-disk roster and allocations to a reviewed digest.
type Approval struct {
	Config *core.GenesisConfig
	Digest [crypto.HashSize]byte
}

func (a *Approval) message() []byte { return []byte(format + ":" + crypto.ToHex(a.Digest)) }

func inspect(c config.ChainConfig) (*Approval, map[string][]byte, error) {
	if c.NetworkID != core.ChainID || len(c.Validators) != 0 || len(c.ValidatorPublicKeys) != 0 {
		return nil, nil, errors.New("mainnet requires a single manifest roster")
	}
	if c.GenesisManifest == "" || len(c.GenesisSigners) < minSigners || len(c.GenesisSigners) > maxSigners {
		return nil, nil, errors.New("mainnet requires genesis_manifest and 2–16 pinned genesis_signers")
	}
	keys := make(map[string][]byte)
	for _, value := range c.GenesisSigners {
		pk, err := publicKey(value)
		if err != nil {
			return nil, nil, err
		}
		id := crypto.ToHex(crypto.DeriveAddress(pk))
		if _, ok := keys[id]; ok {
			return nil, nil, errors.New("duplicate genesis signer")
		}
		keys[id] = pk
	}
	raw, err := read(c.GenesisManifest, maxBytes)
	if err != nil {
		return nil, nil, err
	}
	digest := crypto.Hash256(raw)
	if crypto.ToHex(digest) != c.GenesisDigest {
		return nil, nil, errors.New("genesis digest differs from independent pin")
	}
	var m manifest
	if json.Unmarshal(raw, &m) != nil {
		return nil, nil, errors.New("malformed genesis manifest")
	}
	cfg, err := build(m.Input)
	if err != nil {
		return nil, nil, err
	}
	expected, err := canonical(m.Input, cfg)
	if err != nil || !bytes.Equal(expected, raw) {
		return nil, nil, errors.New("genesis manifest differs from canonical reconstruction")
	}
	return &Approval{Config: cfg, Digest: digest}, keys, nil
}

func signaturePath(path, id string) string { return path + "." + id + ".sig" }

// Sign produces one detached signature without replacing an earlier attestation.
func Sign(c config.ChainConfig, w *crypto.Wallet) error {
	a, keys, err := inspect(c)
	if err != nil {
		return err
	}
	id := crypto.ToHex(w.Address)
	if !bytes.Equal(keys[id], w.PublicKey) || keys[id] == nil {
		return errors.New("unapproved genesis signer")
	}
	sig, err := crypto.Sign(w.PrivateKey, a.message())
	if err != nil {
		return err
	}
	if ok, verifyErr := crypto.Verify(keys[id], a.message(), sig); verifyErr != nil || !ok {
		return errors.New("signer self-check failed")
	}
	return WriteArtifact(signaturePath(c.GenesisManifest, id), sig)
}

// WriteArtifact creates a new local ceremony file and refuses to replace an earlier one.
func WriteArtifact(path string, data []byte) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(filepath.Base(path), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// Verify requires every distinct key pinned outside the signed file.
func Verify(c config.ChainConfig) (*Approval, error) {
	a, keys, err := inspect(c)
	if err != nil {
		return nil, err
	}
	for id, pk := range keys {
		sig, err := read(signaturePath(c.GenesisManifest, id), crypto.SignatureSize)
		if err != nil {
			return nil, fmt.Errorf("read genesis approval: %w", err)
		}
		if ok, err := crypto.Verify(pk, a.message(), sig); err != nil || !ok {
			return nil, errors.New("invalid genesis approval")
		}
	}
	return a, nil
}
