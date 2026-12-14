package zk

import (
	"bufio"
	"crypto/sha3"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
)

const (
	// MinMPCBeaconBytes requires at least 128 bits of post-contribution beacon entropy
	// (e.g. League of Entropy / future block hash) before sealing MPC ceremonies.
	MinMPCBeaconBytes = 16

	// MinMPCContributors recommends at least 2 independent participants for production ceremonies.
	MinMPCContributors = 2

	// maxCeremonyArtifactBytes bounds streaming MPC transcript reads to 512 MiB.
	maxCeremonyArtifactBytes int64 = 512 * 1024 * 1024
)

// MPCStepRecord captures the transcript fingerprint and hash-chain challenge of one contribution.
type MPCStepRecord struct {
	Index        int    `json:"index"`
	FileSHA3     string `json:"file_sha3"`
	ChallengeHex string `json:"challenge_hex"`
}

// Phase1Summary summarizes a verified Powers-of-Tau (Phase 1) MPC ceremony.
type Phase1Summary struct {
	DomainN          uint64          `json:"domain_n"`
	BeaconSHA3       string          `json:"beacon_sha3"`
	CommonsFileSHA3  string          `json:"commons_file_sha3"`
	CommonsDomainLen int             `json:"commons_domain_len"`
	Contributors     []MPCStepRecord `json:"contributors"`
}

// Phase2Summary summarizes a verified circuit-specific (Phase 2) MPC ceremony.
type Phase2Summary struct {
	Circuit        string          `json:"circuit"`
	R1CSDigestSHA3 string          `json:"r1cs_digest_sha3"`
	CommonsSHA3    string          `json:"commons_sha3"`
	BeaconSHA3     string          `json:"beacon_sha3"`
	PKSHA3         string          `json:"pk_sha3"`
	VKSHA3         string          `json:"vk_sha3"`
	Contributors   []MPCStepRecord `json:"contributors"`
}

// InitPhase1 creates an empty initial Powers-of-Tau file for FFT domain size domainN (a power of 2 >= 4).
func InitPhase1(domainN uint64, outPath string) (string, error) {
	if domainN < 4 || ecc.NextPowerOfTwo(domainN) != domainN {
		return "", fmt.Errorf("zk mpc: invalid phase 1 domain N=%d (must be power of 2 >= 4)", domainN)
	}
	p1 := mpcsetup.NewPhase1(domainN)
	sum, err := writeStreamFileWithSHA3(outPath, p1.WriteTo)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}

// ContributePhase1 streams a Phase 1 transcript file, mixes fresh OS CSPRNG entropy,
// and writes the updated contribution file.
func ContributePhase1(inPath, outPath string) (inSHA3Hex, outSHA3Hex, challengeHex string, err error) {
	p1 := new(mpcsetup.Phase1)
	inSum, err := readStreamFileWithSHA3(inPath, p1.ReadFrom)
	if err != nil {
		return "", "", "", fmt.Errorf("zk mpc: read phase 1 input: %w", err)
	}
	p1.Contribute()
	outSum, err := writeStreamFileWithSHA3(outPath, p1.WriteTo)
	if err != nil {
		return "", "", "", fmt.Errorf("zk mpc: write phase 1 output: %w", err)
	}
	return hex.EncodeToString(inSum[:]), hex.EncodeToString(outSum[:]), hex.EncodeToString(p1.Challenge), nil
}

// FinalizePhase1 verifies the complete chain of Phase 1 contributor transcripts
// (contributor 1..k, excluding step 0 initial file) using mpcsetup.VerifyPhase1, applies beaconChallenge,
// and persists the sealed SrsCommons file.
func FinalizePhase1(domainN uint64, beaconChallenge []byte, contribPaths []string, commonsOutPath string) (*Phase1Summary, error) {
	if domainN < 4 || ecc.NextPowerOfTwo(domainN) != domainN {
		return nil, fmt.Errorf("zk mpc: invalid phase 1 domain N=%d", domainN)
	}
	if len(beaconChallenge) < MinMPCBeaconBytes {
		return nil, fmt.Errorf("zk mpc: beacon challenge must be at least %d bytes", MinMPCBeaconBytes)
	}
	if len(contribPaths) == 0 {
		return nil, errors.New("zk mpc: at least 1 contributor file is required")
	}

	contribs := make([]*mpcsetup.Phase1, len(contribPaths))
	steps := make([]MPCStepRecord, len(contribPaths))
	for i, path := range contribPaths {
		p := new(mpcsetup.Phase1)
		sum, err := readStreamFileWithSHA3(path, p.ReadFrom)
		if err != nil {
			return nil, fmt.Errorf("zk mpc: read phase 1 contributor %d: %w", i+1, err)
		}
		contribs[i] = p
		steps[i] = MPCStepRecord{
			Index:        i + 1,
			FileSHA3:     hex.EncodeToString(sum[:]),
			ChallengeHex: hex.EncodeToString(p.Challenge),
		}
	}

	commons, err := mpcsetup.VerifyPhase1(domainN, beaconChallenge, contribs...)
	if err != nil {
		return nil, fmt.Errorf("zk mpc: phase 1 verification failed: %w", err)
	}
	commonsSum, err := writeStreamFileWithSHA3(commonsOutPath, commons.WriteTo)
	if err != nil {
		return nil, fmt.Errorf("zk mpc: write SrsCommons: %w", err)
	}
	beaconSum := sha3.Sum256(beaconChallenge)
	return &Phase1Summary{
		DomainN:          domainN,
		BeaconSHA3:       hex.EncodeToString(beaconSum[:]),
		CommonsFileSHA3:  hex.EncodeToString(commonsSum[:]),
		CommonsDomainLen: len(commons.G1.AlphaTau),
		Contributors:     steps,
	}, nil
}

// InitPhase2 prepares the initial circuit-specific Phase 2 parameters from the compiled R1CS and Phase 1 SrsCommons.
func InitPhase2(circuitName, commonsPath, outPath string) (r1csDigestHex, outSHA3Hex string, domainLen int, err error) {
	r1cs, csys, err := CompileNamedCircuit(circuitName)
	if err != nil {
		return "", "", 0, err
	}
	commons, _, err := loadSrsCommons(commonsPath)
	if err != nil {
		return "", "", 0, err
	}
	if len(commons.G1.AlphaTau) < r1cs.GetNbConstraints() {
		return "", "", 0, fmt.Errorf("zk mpc: commons domain %d smaller than circuit %s constraints %d",
			len(commons.G1.AlphaTau), circuitName, r1cs.GetNbConstraints())
	}
	r1csDigest, err := R1CSDigest(csys)
	if err != nil {
		return "", "", 0, err
	}
	p2 := new(mpcsetup.Phase2)
	p2.Initialize(r1cs, commons)
	outSum, err := writeStreamFileWithSHA3(outPath, p2.WriteTo)
	if err != nil {
		return "", "", 0, fmt.Errorf("zk mpc: write phase 2 init: %w", err)
	}
	return hex.EncodeToString(r1csDigest[:]), hex.EncodeToString(outSum[:]), len(commons.G1.AlphaTau), nil
}

// ContributePhase2 streams a circuit Phase 2 file, contributes fresh delta/sigma randomness,
// and writes the updated contribution file.
func ContributePhase2(inPath, outPath string) (inSHA3Hex, outSHA3Hex, challengeHex string, err error) {
	p2 := new(mpcsetup.Phase2)
	inSum, err := readStreamFileWithSHA3(inPath, p2.ReadFrom)
	if err != nil {
		return "", "", "", fmt.Errorf("zk mpc: read phase 2 input: %w", err)
	}
	p2.Contribute()
	outSum, err := writeStreamFileWithSHA3(outPath, p2.WriteTo)
	if err != nil {
		return "", "", "", fmt.Errorf("zk mpc: write phase 2 output: %w", err)
	}
	return hex.EncodeToString(inSum[:]), hex.EncodeToString(outSum[:]), hex.EncodeToString(p2.Challenge), nil
}

// FinalizePhase2 verifies the Phase 2 contribution chain for circuitName against the compiled
// R1CS and sealed Phase 1 commons, seals with beaconChallenge, and writes <circuitName>.{pk,vk} into outDir.
func FinalizePhase2(circuitName, commonsPath string, beaconChallenge []byte, contribPaths []string, outDir string) (*Phase2Summary, error) {
	if len(beaconChallenge) < MinMPCBeaconBytes {
		return nil, fmt.Errorf("zk mpc: beacon challenge must be at least %d bytes", MinMPCBeaconBytes)
	}
	if len(contribPaths) == 0 {
		return nil, errors.New("zk mpc: at least 1 phase 2 contributor file is required")
	}
	r1cs, csys, err := CompileNamedCircuit(circuitName)
	if err != nil {
		return nil, err
	}
	commons, commonsSum, err := loadSrsCommons(commonsPath)
	if err != nil {
		return nil, err
	}
	if len(commons.G1.AlphaTau) < r1cs.GetNbConstraints() {
		return nil, fmt.Errorf("zk mpc: commons domain %d smaller than circuit %s constraints %d",
			len(commons.G1.AlphaTau), circuitName, r1cs.GetNbConstraints())
	}
	r1csDigest, err := R1CSDigest(csys)
	if err != nil {
		return nil, err
	}

	contribs := make([]*mpcsetup.Phase2, len(contribPaths))
	steps := make([]MPCStepRecord, len(contribPaths))
	for i, path := range contribPaths {
		p := new(mpcsetup.Phase2)
		sum, err := readStreamFileWithSHA3(path, p.ReadFrom)
		if err != nil {
			return nil, fmt.Errorf("zk mpc: read phase 2 contributor %d: %w", i+1, err)
		}
		contribs[i] = p
		steps[i] = MPCStepRecord{
			Index:        i + 1,
			FileSHA3:     hex.EncodeToString(sum[:]),
			ChallengeHex: hex.EncodeToString(p.Challenge),
		}
	}

	pk, vk, err := mpcsetup.VerifyPhase2(r1cs, commons, beaconChallenge, contribs...)
	if err != nil {
		return nil, fmt.Errorf("zk mpc: phase 2 verification failed for %s: %w", circuitName, err)
	}
	pkBytes, err := MarshalProvingKey(pk)
	if err != nil {
		return nil, fmt.Errorf("zk mpc: marshal proving key: %w", err)
	}
	vkBytes, err := MarshalVerifyingKey(vk)
	if err != nil {
		return nil, fmt.Errorf("zk mpc: marshal verifying key: %w", err)
	}
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return nil, fmt.Errorf("zk mpc: create output directory: %w", err)
	}
	if err := writeKeyFile(outDir, circuitName+".pk", pkBytes); err != nil {
		return nil, err
	}
	if err := writeKeyFile(outDir, circuitName+".vk", vkBytes); err != nil {
		return nil, err
	}

	pkSum := sha3.Sum256(pkBytes)
	vkSum := sha3.Sum256(vkBytes)
	beaconSum := sha3.Sum256(beaconChallenge)
	return &Phase2Summary{
		Circuit:        circuitName,
		R1CSDigestSHA3: hex.EncodeToString(r1csDigest[:]),
		CommonsSHA3:    hex.EncodeToString(commonsSum[:]),
		BeaconSHA3:     hex.EncodeToString(beaconSum[:]),
		PKSHA3:         hex.EncodeToString(pkSum[:]),
		VKSHA3:         hex.EncodeToString(vkSum[:]),
		Contributors:   steps,
	}, nil
}

func loadSrsCommons(path string) (*mpcsetup.SrsCommons, [32]byte, error) {
	commons := new(mpcsetup.SrsCommons)
	sum, err := readStreamFileWithSHA3(path, commons.ReadFrom)
	if err != nil {
		return nil, [32]byte{}, fmt.Errorf("zk mpc: read SrsCommons: %w", err)
	}
	return commons, sum, nil
}

func readStreamFileWithSHA3(path string, readFn func(io.Reader) (int64, error)) ([32]byte, error) {
	var sum [32]byte
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		return sum, err
	}
	if info.IsDir() || info.Size() <= 0 || info.Size() > maxCeremonyArtifactBytes {
		return sum, fmt.Errorf("zk mpc: file %s invalid size %d", clean, info.Size())
	}
	f, err := os.Open(clean) // #nosec G304 -- bounded operator-supplied ceremony transcript path
	if err != nil {
		return sum, err
	}
	defer func() { _ = f.Close() }()

	h := sha3.New256()
	limited := io.LimitReader(f, maxCeremonyArtifactBytes+1)
	bufR := bufio.NewReaderSize(io.TeeReader(limited, h), 64*1024)
	if _, err := readFn(bufR); err != nil {
		return sum, err
	}
	// Drain any remaining buffered bytes up to the file size and ensure no unconsumed trailing bytes or limit breach.
	var extra [1]byte
	if n, err := bufR.Read(extra[:]); n > 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return sum, fmt.Errorf("zk mpc: unexpected trailing bytes or read error in %s", clean)
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

func writeStreamFileWithSHA3(path string, writeFn func(io.Writer) (int64, error)) ([32]byte, error) {
	var sum [32]byte
	clean := filepath.Clean(path)
	if dir := filepath.Dir(clean); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return sum, err
		}
	}
	f, err := os.OpenFile(clean, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- operator-configured output transcript path
	if err != nil {
		return sum, err
	}
	h := sha3.New256()
	bw := bufio.NewWriterSize(io.MultiWriter(f, h), 64*1024)
	if _, err := writeFn(bw); err != nil {
		_ = f.Close()
		return sum, err
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return sum, err
	}
	if err := f.Close(); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}
