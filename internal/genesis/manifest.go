// Package genesis prepares and verifies canonical, independently approved ONXC mainnet manifests.
package genesis

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	maxBytes      = 1 << 20
	format        = "ONXC-MAINNET-GENESIS-V1"
	minValidators = 4
	maxValidators = 128
)

type Validator struct {
	Address   string `json:"address"`
	PublicKey string `json:"public_key"`
	Power     uint64 `json:"voting_power"`
}

type Input struct {
	TimestampNS int64       `json:"timestamp_ns"`
	Treasury    string      `json:"treasury"`
	Liquidity   string      `json:"liquidity"`
	Staking     string      `json:"staking"`
	Validators  []Validator `json:"validators"`
}

type manifest struct {
	Format    string `json:"format"`
	Network   uint32 `json:"network_id"`
	Protocol  uint32 `json:"protocol_version"`
	Input     Input  `json:"input"`
	Treasury  uint64 `json:"treasury_nano"`
	Liquidity uint64 `json:"liquidity_nano"`
	Staking   uint64 `json:"staking_nano"`
	Hash      string `json:"genesis_hash"`
	Root      string `json:"state_root"`
}

func publicKey(value string) ([]byte, error) {
	key, err := hex.DecodeString(value)
	if err != nil || len(key) != crypto.PublicKeySize || hex.EncodeToString(key) != value || bytes.Equal(key, make([]byte, crypto.PublicKeySize)) {
		return nil, errors.New("invalid canonical ML-DSA-65 public key")
	}
	return key, nil
}

func build(in Input) (*core.GenesisConfig, error) {
	if in.TimestampNS <= 0 || len(in.Validators) < minValidators || len(in.Validators) > maxValidators {
		return nil, errors.New("invalid timestamp or validator count")
	}
	var reserves [3][crypto.AddressSize]byte
	for i, value := range []string{in.Treasury, in.Liquidity, in.Staking} {
		addr, err := crypto.HexToHash(value)
		if err != nil || crypto.ToHex(addr) != value {
			return nil, errors.New("invalid reserve address")
		}
		reserves[i] = addr
	}
	vals := make([]core.GenesisValidator, len(in.Validators))
	for i, v := range in.Validators {
		pk, err := publicKey(v.PublicKey)
		if err != nil {
			return nil, err
		}
		addr := crypto.DeriveAddress(pk)
		if v.Power != 1 || crypto.ToHex(addr) != v.Address {
			return nil, fmt.Errorf("validator %d has inconsistent identity or power", i)
		}
		for _, reserve := range reserves {
			if addr == reserve {
				return nil, errors.New("validator cannot control reserve address")
			}
		}
		vals[i] = core.GenesisValidator{Address: addr, PublicKey: pk, VotingPower: v.Power}
	}
	cfg, err := core.NewMainnetGenesisConfig(reserves[0], reserves[1], reserves[2], vals)
	if err != nil {
		return nil, err
	}
	cfg.Timestamp = in.TimestampNS
	return cfg, nil
}

func canonical(in Input, cfg *core.GenesisConfig) ([]byte, error) {
	block := cfg.Build()
	m := manifest{Format: format, Network: core.ChainID, Protocol: core.ProtocolVersion, Input: in,
		Treasury: core.TreasuryAllocation, Liquidity: core.LiquidityReserve, Staking: core.StakingBootstrap,
		Hash: crypto.ToHex(block.Hash), Root: crypto.ToHex(block.Header.StateRoot)}
	return json.Marshal(m)
}

// Prepare returns the exact bytes to review, hash and sign.
func Prepare(in Input) ([]byte, error) {
	cfg, err := build(in)
	if err != nil {
		return nil, err
	}
	return canonical(in, cfg)
}

func read(path string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(path)
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	return readBounded(root, name, limit)
}

// Enforce the limit on the bytes read, including files that grow after Lstat.
func readBounded(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("cannot read bounded genesis data")
	}
	return data, nil
}

// PrepareFile rejects unknown fields and extra JSON documents in operator drafts.
func PrepareFile(path string) ([]byte, error) {
	raw, err := read(path, maxBytes)
	if err != nil {
		return nil, err
	}
	var in Input
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid genesis draft")
	}
	return Prepare(in)
}
