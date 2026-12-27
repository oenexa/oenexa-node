package consensus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

var (
	ErrEquivocationPrevented  = errors.New("anti-slashing: conflicting vote prevented (equivocation)")
	ErrStaleVote              = errors.New("anti-slashing: vote height below water mark")
	ErrDuplicateBlockProposal = errors.New("anti-slashing: conflicting block proposal prevented")
)

// ValidatorSigner defines the interface for signing consensus votes and block proposals.
// Implementations range from LocalSigner (with memory anti-slashing guards) to remote
// Cloud KMS (AWS KMS, Google Cloud KMS, HashiCorp Vault) or PKCS#11 HSM appliances.
type ValidatorSigner interface {
	Address() [crypto.AddressSize]byte
	PublicKey() []byte
	SignVote(v *Vote) error
	SignBlock(blk *core.Block) error
}

type voteKey struct {
	round    uint32
	voteType uint8
}

// LocalSigner signs votes and blocks using in-memory ML-DSA-65 keys,
// strictly enforcing high-water mark protection against double-signing.
type LocalSigner struct {
	mu      sync.Mutex
	address [crypto.AddressSize]byte
	pubKey  []byte
	privKey []byte

	// High-water mark state
	lastVoteHeight uint64
	votesAtHeight  map[voteKey][crypto.HashSize]byte
	hasVoted       bool

	lastBlockHeight uint64
	lastBlockHash   [crypto.HashSize]byte
	hasProposed     bool

	hwmPath string
}

type persistentHWMState struct {
	Address         [crypto.AddressSize]byte         `json:"address"`
	LastVoteHeight  uint64                           `json:"last_vote_height"`
	VotesAtHeight   map[string][crypto.HashSize]byte `json:"votes_at_height"`
	HasVoted        bool                             `json:"has_voted"`
	LastBlockHeight uint64                           `json:"last_block_height"`
	LastBlockHash   [crypto.HashSize]byte            `json:"last_block_hash"`
	HasProposed     bool                             `json:"has_proposed"`
}

// NewLocalSigner creates an in-memory validator signer with post-quantum keys and anti-slashing protection.
func NewLocalSigner(addr [crypto.AddressSize]byte, pubKey, privKey []byte) *LocalSigner {
	return &LocalSigner{
		address:       addr,
		pubKey:        pubKey,
		privKey:       privKey,
		votesAtHeight: make(map[voteKey][crypto.HashSize]byte),
	}
}

// OpenPersistentLocalSigner loads or creates a disk-backed anti-slashing signer whose
// high-water marks are fsynced atomically before any vote or proposal signature is returned.
func OpenPersistentLocalSigner(addr [crypto.AddressSize]byte, pubKey, privKey []byte, hwmPath string) (*LocalSigner, error) {
	if hwmPath == "" {
		return nil, errors.New("persistent signer path cannot be empty")
	}
	s := NewLocalSigner(addr, pubKey, privKey)
	s.hwmPath = hwmPath
	data, err := os.ReadFile(hwmPath) // #nosec G304 -- trusted configured validator HWM path
	if err == nil && len(data) > 0 {
		var st persistentHWMState
		if err := json.Unmarshal(data, &st); err != nil {
			return nil, fmt.Errorf("corrupt signer HWM file %s: %w", hwmPath, err)
		}
		if st.Address != ([crypto.AddressSize]byte{}) && st.Address != addr {
			return nil, errors.New("signer HWM file belongs to a different validator address")
		}
		s.lastVoteHeight = st.LastVoteHeight
		s.hasVoted = st.HasVoted
		s.lastBlockHeight = st.LastBlockHeight
		s.lastBlockHash = st.LastBlockHash
		s.hasProposed = st.HasProposed
		for kStr, h := range st.VotesAtHeight {
			var round uint32
			var vType uint8
			if n, err := fmt.Sscanf(kStr, "%d:%d", &round, &vType); err != nil || n != 2 {
				return nil, fmt.Errorf("corrupt signer HWM vote entry key %q", kStr)
			}
			s.votesAtHeight[voteKey{round: round, voteType: vType}] = h
		}
	} else if !errors.Is(err, os.ErrNotExist) && err != nil {
		return nil, fmt.Errorf("read signer HWM file: %w", err)
	}
	return s, nil
}

func (s *LocalSigner) persistHWMLocked() error {
	if s.hwmPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.hwmPath), 0o700); err != nil {
		return fmt.Errorf("create signer HWM directory: %w", err)
	}
	votesOut := make(map[string][crypto.HashSize]byte, len(s.votesAtHeight))
	for k, h := range s.votesAtHeight {
		votesOut[fmt.Sprintf("%d:%d", k.round, k.voteType)] = h
	}
	st := persistentHWMState{
		Address:         s.address,
		LastVoteHeight:  s.lastVoteHeight,
		VotesAtHeight:   votesOut,
		HasVoted:        s.hasVoted,
		LastBlockHeight: s.lastBlockHeight,
		LastBlockHash:   s.lastBlockHash,
		HasProposed:     s.hasProposed,
	}
	payload, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := s.hwmPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- atomic temp file alongside configured HWM path
	if err != nil {
		return err
	}
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, s.hwmPath)
}

// EnsureHWMFloor guarantees the persisted validator high-water mark at hwmPath
// strictly rejects any future vote or block proposal at or below committedHeight
// (used during disaster-recovery database restoration to prevent double-signing
// on a fresh host). Existing higher HWMs are never lowered.
func EnsureHWMFloor(hwmPath string, committedHeight uint64) error {
	if hwmPath == "" || committedHeight == 0 {
		return nil
	}
	nextSafeHeight := committedHeight + 1
	var st persistentHWMState
	if data, err := os.ReadFile(hwmPath); err == nil && len(data) > 0 { // #nosec G304 -- operator-configured HWM file
		if err := json.Unmarshal(data, &st); err != nil {
			return fmt.Errorf("corrupt existing HWM file %s: %w", hwmPath, err)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read existing HWM file: %w", err)
	}
	changed := false
	if !st.HasVoted || st.LastVoteHeight < nextSafeHeight {
		st.LastVoteHeight = nextSafeHeight
		st.VotesAtHeight = nil
		st.HasVoted = true
		changed = true
	}
	if !st.HasProposed || st.LastBlockHeight < nextSafeHeight {
		st.LastBlockHeight = nextSafeHeight
		st.LastBlockHash = [crypto.HashSize]byte{}
		st.HasProposed = true
		changed = true
	}
	if !changed {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(hwmPath), 0o700); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := hwmPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- atomic temp file alongside configured HWM path
	if err != nil {
		return err
	}
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, hwmPath)
}

// Address returns the validator address.
func (s *LocalSigner) Address() [crypto.AddressSize]byte {
	return s.address
}

// PublicKey returns the ML-DSA-65 public key bytes.
func (s *LocalSigner) PublicKey() []byte {
	return s.pubKey
}

// SignVote signs a consensus vote after checking for equivocation.
func (s *LocalSigner) SignVote(v *Vote) error {
	if len(s.privKey) == 0 {
		return errors.New("no private key available for signing")
	}
	return s.signVoteWithFn(v, func(payload []byte) ([]byte, error) {
		return crypto.Sign(s.privKey, payload)
	})
}

// signVoteWithFn enforces high-water mark anti-slashing invariants across all (round, voteType)
// pairs at the current highest height, preventing vote-type toggling equivocation.
func (s *LocalSigner) signVoteWithFn(v *Vote, signFn func([]byte) ([]byte, error)) error {
	if v == nil {
		return errors.New("nil vote")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	key := voteKey{round: v.Round, voteType: v.Type}
	if s.hasVoted {
		if v.Height < s.lastVoteHeight {
			return fmt.Errorf("%w: vote height %d < last signed height %d", ErrStaleVote, v.Height, s.lastVoteHeight)
		}
		if v.Height == s.lastVoteHeight {
			if prevHash, exists := s.votesAtHeight[key]; exists && prevHash != v.BlockHash {
				return fmt.Errorf("%w: conflicting hash %x vs %x at height %d round %d",
					ErrEquivocationPrevented, v.BlockHash[:8], prevHash[:8], v.Height, v.Round)
			}
		}
	}

	sig, err := signFn(v.payload())
	if err != nil {
		return err
	}

	prevHeight := s.lastVoteHeight
	prevVotes := s.votesAtHeight
	prevHasVoted := s.hasVoted

	if !s.hasVoted || v.Height > s.lastVoteHeight {
		s.lastVoteHeight = v.Height
		s.votesAtHeight = make(map[voteKey][crypto.HashSize]byte)
	}
	s.votesAtHeight[key] = v.BlockHash
	s.hasVoted = true
	if err := s.persistHWMLocked(); err != nil {
		s.lastVoteHeight = prevHeight
		s.votesAtHeight = prevVotes
		s.hasVoted = prevHasVoted
		return fmt.Errorf("persist anti-slashing vote HWM: %w", err)
	}
	v.Signature = sig
	return nil
}

// SignBlock signs a block after checking for proposal equivocation.
func (s *LocalSigner) SignBlock(blk *core.Block) error {
	if len(s.privKey) == 0 {
		return errors.New("no private key available for signing")
	}
	return s.signBlockWithFn(blk, func(payload []byte) ([]byte, error) {
		return crypto.Sign(s.privKey, payload)
	})
}

func (s *LocalSigner) signBlockWithFn(blk *core.Block, signFn func([]byte) ([]byte, error)) error {
	if blk == nil {
		return errors.New("nil block")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	computedHash := blk.ComputeHash()

	if s.hasProposed {
		if blk.Header.Height < s.lastBlockHeight {
			return fmt.Errorf("%w: block height %d < last proposed height %d", ErrStaleVote, blk.Header.Height, s.lastBlockHeight)
		}
		if blk.Header.Height == s.lastBlockHeight && s.lastBlockHash != [crypto.HashSize]byte{} && s.lastBlockHash != computedHash {
			return fmt.Errorf("%w: conflicting block hash at height %d", ErrDuplicateBlockProposal, blk.Header.Height)
		}
	}

	payload := blk.SigningPayload()
	sig, err := signFn(payload)
	if err != nil {
		return err
	}
	_ = payload

	prevHeight := s.lastBlockHeight
	prevHash := s.lastBlockHash
	prevProposed := s.hasProposed
	s.lastBlockHeight = blk.Header.Height
	s.lastBlockHash = computedHash
	s.hasProposed = true
	if err := s.persistHWMLocked(); err != nil {
		s.lastBlockHeight = prevHeight
		s.lastBlockHash = prevHash
		s.hasProposed = prevProposed
		return fmt.Errorf("persist anti-slashing block HWM: %w", err)
	}
	blk.Signature = sig
	blk.Hash = computedHash
	return nil
}
