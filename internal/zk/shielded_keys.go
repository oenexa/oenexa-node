package zk

import (
	"errors"
	"fmt"

	"github.com/consensys/gnark/backend/groth16"
)

const (
	shieldPKFile   = "shield.pk"
	unshieldPKFile = "unshield.pk"
	transferPKFile = "transfer.pk"
)

// SaveBundleDir persists both Groth16 VerifyingKeys (*.vk) and ProvingKeys (*.pk)
// into dir for wallet/prover clients alongside full-node verification.
func (k *ShieldedKeys) SaveBundleDir(dir string) error {
	if k == nil || k.VK == nil || k.PK.Shield == nil || k.PK.Unshield == nil || k.PK.Transfer == nil {
		return errors.New("zk: incomplete shielded key bundle")
	}
	if err := k.VK.SaveDir(dir); err != nil {
		return err
	}
	files := []struct {
		name string
		pk   groth16.ProvingKey
	}{
		{shieldPKFile, k.PK.Shield},
		{unshieldPKFile, k.PK.Unshield},
		{transferPKFile, k.PK.Transfer},
	}
	for _, item := range files {
		raw, err := MarshalProvingKey(item.pk)
		if err != nil {
			return err
		}
		if err := writeKeyFile(dir, item.name, raw); err != nil {
			return err
		}
	}
	return nil
}

// LoadShieldedKeys compiles the shielded constraint systems, verifies and loads
// VerifyingKeys from dir (against optional expectedVKSHA3Hex), and loads ProvingKeys.
func LoadShieldedKeys(dir, expectedVKSHA3Hex string) (*ShieldedKeys, error) {
	vks, err := LoadShieldedVerifyingKeys(dir, expectedVKSHA3Hex)
	if err != nil {
		return nil, err
	}
	cs, err := CompileShieldedCS()
	if err != nil {
		return nil, err
	}
	loadPK := func(name string) (groth16.ProvingKey, error) {
		raw, rErr := readBoundedFileWithLimit(dir, name, maxProvingKeyBytes)
		if rErr != nil {
			return nil, fmt.Errorf("zk: load %s: %w", name, rErr)
		}
		return UnmarshalProvingKey(raw)
	}
	sPK, err := loadPK(shieldPKFile)
	if err != nil {
		return nil, err
	}
	uPK, err := loadPK(unshieldPKFile)
	if err != nil {
		return nil, err
	}
	tPK, err := loadPK(transferPKFile)
	if err != nil {
		return nil, err
	}
	keys := &ShieldedKeys{CS: cs, VK: vks}
	keys.PK.Shield = sPK
	keys.PK.Unshield = uPK
	keys.PK.Transfer = tPK
	return keys, nil
}
