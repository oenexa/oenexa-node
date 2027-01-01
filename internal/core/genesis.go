package core

import (
	"bytes"
	"errors"
	"fmt"
	"math/bits"
	"sort"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mpt"
)

// GenesisValidator describes an initial consensus validator committed at genesis.
type GenesisValidator struct {
	Address     [crypto.AddressSize]byte
	PublicKey   []byte
	VotingPower uint64
}

// GenesisConfig holds the parameters used to build the genesis block.
type GenesisConfig struct {
	ChainID       int
	Timestamp     int64
	ValidatorAddr [crypto.AddressSize]byte
	Validators    []GenesisValidator
	Allocations   map[[crypto.AddressSize]byte]uint64
}

// DefaultGenesisConfig returns a sensible genesis config for a network.
// When multiple genesis validators are supplied, GenesisPremine (10M ONXC) is
// split among them so aggregate genesis supply never exceeds GenesisPremine.
func DefaultGenesisConfig(validators [][crypto.AddressSize]byte) *GenesisConfig {
	alloc := make(map[[crypto.AddressSize]byte]uint64)
	if len(validators) == 1 {
		alloc[validators[0]] = GenesisPremine
	} else if len(validators) > 1 {
		share := GenesisPremine / uint64(len(validators))
		rem := GenesisPremine % uint64(len(validators))
		for i, v := range validators {
			amt := share
			if i == 0 {
				amt += rem
			}
			alloc[v] += amt
		}
	}
	// The first validator acts as the nominal proposer of the genesis block
	proposer := [crypto.AddressSize]byte{}
	if len(validators) > 0 {
		proposer = validators[0]
	}
	return &GenesisConfig{
		ChainID:       ChainID,
		Timestamp:     time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano(),
		ValidatorAddr: proposer,
		Allocations:   alloc,
	}
}

// NewMainnetGenesisConfig constructs a validated mainnet genesis configuration
// enforcing the exact 10,000,000 ONXC premine split:
//   - TreasuryAllocation (5,000,000 ONXC) -> treasuryAddr
//   - LiquidityReserve   (3,000,000 ONXC) -> liquidityAddr (included inside GenesisPremine)
//   - StakingBootstrap   (2,000,000 ONXC) -> stakingBootstrapAddr
// All three reserve addresses must be distinct and non-zero to prevent accidental double allocation.
func NewMainnetGenesisConfig(
	treasuryAddr, liquidityAddr, stakingBootstrapAddr [crypto.AddressSize]byte,
	validators []GenesisValidator,
) (*GenesisConfig, error) {
	if err := VerifyPremineSplit(); err != nil {
		return nil, err
	}
	zero := [crypto.AddressSize]byte{}
	if treasuryAddr == zero || liquidityAddr == zero || stakingBootstrapAddr == zero {
		return nil, errors.New("genesis premine reserve addresses must be non-zero")
	}
	if treasuryAddr == liquidityAddr || treasuryAddr == stakingBootstrapAddr || liquidityAddr == stakingBootstrapAddr {
		return nil, errors.New("genesis premine reserve addresses must be distinct to preserve accounting separation")
	}
	if len(validators) == 0 {
		return nil, errors.New("mainnet genesis requires at least one validator")
	}

	alloc := map[[crypto.AddressSize]byte]uint64{
		treasuryAddr:         TreasuryAllocation,
		liquidityAddr:        LiquidityReserve,
		stakingBootstrapAddr: StakingBootstrap,
	}
	cfg := &GenesisConfig{
		ChainID:       ChainID,
		Timestamp:     time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano(),
		ValidatorAddr: validators[0].Address,
		Validators:    validators,
		Allocations:   alloc,
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// TotalAllocation returns the sum of all genesis allocations with overflow protection.
func (cfg *GenesisConfig) TotalAllocation() (uint64, error) {
	if cfg == nil {
		return 0, errors.New("nil genesis config")
	}
	var total uint64
	for _, bal := range cfg.Allocations {
		sum, carry := bits.Add64(total, bal, 0)
		if carry != 0 {
			return 0, errors.New("genesis allocation sum overflows uint64")
		}
		total = sum
	}
	return total, nil
}

// Validate checks that genesis allocations fit within GenesisPremine (preserving MaxSupply after emissions)
// and that ChainID, timestamps, and any configured genesis validators are well-formed.
func (cfg *GenesisConfig) Validate() error {
	total, err := cfg.TotalAllocation()
	if err != nil {
		return err
	}
	if total > GenesisPremine {
		return fmt.Errorf("genesis allocation %d exceeds GenesisPremine %d", total, GenesisPremine)
	}
	if cfg.ChainID <= 0 {
		return fmt.Errorf("genesis chain id %d must be positive", cfg.ChainID)
	}
	if cfg.Timestamp <= 0 {
		return errors.New("genesis timestamp must be positive")
	}
	if bal, hasZero := cfg.Allocations[[crypto.AddressSize]byte{}]; hasZero && bal > 0 {
		return errors.New("genesis allocation to zero address disallowed")
	}
	if len(cfg.Validators) > 0 {
		seenVal := make(map[[crypto.AddressSize]byte]bool, len(cfg.Validators))
		for i, v := range cfg.Validators {
			if v.VotingPower == 0 {
				return fmt.Errorf("genesis validator %d has zero voting power", i)
			}
			if seenVal[v.Address] {
				return fmt.Errorf("duplicate genesis validator address at index %d", i)
			}
			seenVal[v.Address] = true
			if len(v.PublicKey) != crypto.PublicKeySize {
				return fmt.Errorf("genesis validator %d invalid public key size", i)
			}
			if crypto.DeriveAddress(v.PublicKey) != v.Address {
				return fmt.Errorf("genesis validator %d address does not match public key", i)
			}
		}
	}
	return nil
}

// Build creates and returns the genesis block (height 0, no transactions).
func (cfg *GenesisConfig) Build() *Block {
	var prevHash [crypto.HashSize]byte
	stateRoot := genesisStateRoot(cfg.Allocations)

	hdr := BlockHeader{
		Version:       ProtocolVersion,
		Height:        0,
		PrevHash:      prevHash,
		MerkleRoot:    EmptyMerkleRoot(),
		StateRoot:     stateRoot,
		Timestamp:     cfg.Timestamp,
		ValidatorAddr: cfg.ValidatorAddr,
		GasUsed:       0,
		GasLimit:      BlockGasLimit,
		BaseFee:       InitialBaseFee, // seed the EIP-1559 fee market
		BurnedFees:    0,
	}
	blk := &Block{Header: hdr, Txs: nil}
	blk.Hash = blk.ComputeHash()
	return blk
}

// genesisStateRoot produces the deterministic Sparse Merkle Trie root matching StateDB.CommitRoot.
func genesisStateRoot(allocs map[[crypto.AddressSize]byte]uint64) [crypto.HashSize]byte {
	return (&GenesisConfig{Allocations: allocs}).AllocationTrie().Root()
}

// AllocationTrie reconstructs a fresh trie for genesis balance proofs.
func (cfg *GenesisConfig) AllocationTrie() *mpt.Trie {
	allocs := cfg.Allocations
	keys := make([][crypto.AddressSize]byte, 0, len(allocs))
	for k := range allocs {
		keys = append(keys, k)
	}
	// sort.Slice with bytes.Compare for deterministic insertion order.
	sort.Slice(keys, func(i, j int) bool {
		return bytes.Compare(keys[i][:], keys[j][:]) < 0
	})

	tr := mpt.New(nil)
	for _, k := range keys {
		valHash := mpt.EncodeAccountHash(0, allocs[k], crypto.ZeroHash, crypto.ZeroHash)
		_ = tr.Update(k, valHash)
	}
	return tr
}
