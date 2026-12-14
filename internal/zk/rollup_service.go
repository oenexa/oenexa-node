package zk

import (
	"crypto/sha3"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"math/bits"
	"os"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/constraint"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/frontend/cs/r1cs"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	rollupBatchProofMagic = "ONXRB1"
	rollupVKFile          = "rollup_tx.vk"
	// MaxRollupChunkProofs bounds serialized Groth16 chunks per batch proof.
	MaxRollupChunkProofs = 4096
)

// RollupKeys bundles compiled R1CS, ProvingKey, and VerifyingKey for RollupTxStepCircuit.
type RollupKeys struct {
	CS constraint.ConstraintSystem
	PK groth16.ProvingKey
	VK groth16.VerifyingKey
}

// CompileRollupCS compiles RollupTxStepCircuit into a BN254 R1CS constraint system.
func CompileRollupCS() (constraint.ConstraintSystem, error) {
	cs, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, &RollupTxStepCircuit{})
	if err != nil {
		return nil, fmt.Errorf("zk: compile RollupTxStepCircuit: %w", err)
	}
	return cs, nil
}

// SetupDevRollupKeys runs Groth16 setup for dev/test L2 validity proving.
func SetupDevRollupKeys() (*RollupKeys, error) {
	cs, err := CompileRollupCS()
	if err != nil {
		return nil, err
	}
	pk, vk, err := groth16.Setup(cs)
	if err != nil {
		return nil, fmt.Errorf("zk: setup RollupTxStepCircuit: %w", err)
	}
	return &RollupKeys{CS: cs, PK: pk, VK: vk}, nil
}

// SaveRollupVKDir saves rollup_tx.vk inside dir and returns its SHA-3-256 hex digest.
func SaveRollupVKDir(dir string, vk groth16.VerifyingKey) (string, error) {
	if vk == nil {
		return "", errors.New("zk: nil rollup verifying key")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("zk: create key dir: %w", err)
	}
	raw, err := MarshalVerifyingKey(vk)
	if err != nil {
		return "", err
	}
	if err := writeKeyFile(dir, rollupVKFile, raw); err != nil {
		return "", err
	}
	sum := sha3.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// LoadRollupVerifyingKey loads rollup_tx.vk from dir and verifies an optional SHA-3-256 pin.
func LoadRollupVerifyingKey(dir, expectedSHA3Hex string) (groth16.VerifyingKey, error) {
	if dir == "" {
		return nil, errors.New("zk: verifying_key_dir cannot be empty")
	}
	want, hasPin, err := parseDigestHex(expectedSHA3Hex)
	if err != nil {
		return nil, err
	}
	raw, err := readBoundedKeyFile(dir, rollupVKFile)
	if err != nil {
		return nil, fmt.Errorf("zk: load %s: %w", rollupVKFile, err)
	}
	vk, err := UnmarshalVerifyingKey(raw)
	if err != nil {
		return nil, err
	}
	if hasPin {
		got := sha3.Sum256(raw)
		if got != want {
			return nil, fmt.Errorf("zk: rollup vk digest mismatch: got %x, want %x", got[:8], want[:8])
		}
	}
	return vk, nil
}

// EncodeRollupBatchProof encodes ordered intermediate state roots and per-tx Groth16 proofs.
// Roots has length N+1 where N = len(Proofs) (even N=0 carries [PreRoot]).
func EncodeRollupBatchProof(roots [][32]byte, proofs [][]byte) ([]byte, error) {
	if len(proofs) > MaxRollupChunkProofs || len(roots) != len(proofs)+1 {
		return nil, errors.New("zk: invalid rollup batch proof structure")
	}
	out := make([]byte, 0, len(rollupBatchProofMagic)+4+len(roots)*32+len(proofs)*256)
	out = append(out, rollupBatchProofMagic...)
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], uint32(len(proofs))) // #nosec G115 -- guarded by MaxRollupChunkProofs
	out = append(out, b4[:]...)
	for _, r := range roots {
		out = append(out, r[:]...)
	}
	for _, p := range proofs {
		if len(p) == 0 || len(p) > maxGroth16ProofBytes {
			return nil, errors.New("zk: invalid rollup chunk proof size")
		}
		out = appendBytesLengthPrefixed(out, p)
	}
	return out, nil
}

// DecodeRollupBatchProof parses and validates bounds on an "ONXRB1" rollup batch proof.
func DecodeRollupBatchProof(data []byte) (roots [][32]byte, proofs [][]byte, err error) {
	if len(data) < len(rollupBatchProofMagic)+4 || string(data[:len(rollupBatchProofMagic)]) != rollupBatchProofMagic {
		return nil, nil, errors.New("zk: invalid rollup batch proof header")
	}
	off := len(rollupBatchProofMagic)
	count := binary.BigEndian.Uint32(data[off : off+4])
	off += 4
	if count > MaxRollupChunkProofs {
		return nil, nil, errors.New("zk: rollup batch proof count exceeds limit")
	}
	numRoots := int(count) + 1
	if len(data)-off < numRoots*32 {
		return nil, nil, errors.New("zk: truncated rollup batch intermediate roots")
	}
	roots = make([][32]byte, numRoots)
	for i := 0; i < numRoots; i++ {
		copy(roots[i][:], data[off:off+32])
		off += 32
	}
	proofs = make([][]byte, int(count))
	for i := 0; i < int(count); i++ {
		if len(data)-off < 4 {
			return nil, nil, errors.New("zk: truncated rollup chunk proof length")
		}
		pLen := binary.BigEndian.Uint32(data[off : off+4])
		off += 4
		if pLen == 0 || pLen > maxGroth16ProofBytes || len(data)-off < int(pLen) {
			return nil, nil, errors.New("zk: invalid rollup chunk proof length")
		}
		pCopy := make([]byte, int(pLen))
		copy(pCopy, data[off:off+int(pLen)])
		proofs[i] = pCopy
		off += int(pLen)
	}
	if off != len(data) {
		return nil, nil, errors.New("zk: trailing bytes in rollup batch proof")
	}
	return roots, proofs, nil
}

func witnessToVars(sibs [RollupTreeDepth]*big.Int) [RollupTreeDepth]frontend.Variable {
	var out [RollupTreeDepth]frontend.Variable
	for i := 0; i < RollupTreeDepth; i++ {
		out[i] = new(big.Int).Set(sibs[i])
	}
	return out
}

func zeroSiblingsVars() [RollupTreeDepth]frontend.Variable {
	var out [RollupTreeDepth]frontend.Variable
	for i := 0; i < RollupTreeDepth; i++ {
		out[i] = 0
	}
	return out
}

// ProveRollupStep executes one L2 transfer on tree, updating it deterministically and
// returning the Groth16 proof alongside (preRoot, postRoot) 32-byte commitments.
func ProveRollupStep(
	keys *RollupKeys,
	tree *ZKStateTree,
	tx *core.Transaction,
	feeCollector [crypto.AddressSize]byte,
) (preRoot, postRoot [32]byte, proofBytes []byte, err error) {
	if keys == nil || keys.CS == nil || keys.PK == nil {
		return preRoot, postRoot, nil, errors.New("zk rollup: nil keys, tree, or tx")
	}
	work, preRoot, postRoot, assign, err := buildRollupStepAssignment(tree, tx, feeCollector)
	if err != nil {
		return preRoot, postRoot, nil, err
	}
	proofBytes, err = proveCircuit(keys.CS, keys.PK, assign)
	if err != nil {
		return preRoot, postRoot, nil, err
	}
	// Commit mutated tree only after Groth16 proving succeeds.
	tree.replaceFrom(work)
	return preRoot, postRoot, proofBytes, nil
}

func buildRollupStepAssignment(
	tree *ZKStateTree,
	tx *core.Transaction,
	feeCollector [crypto.AddressSize]byte,
) (work *ZKStateTree, preRoot, postRoot [32]byte, assign *RollupTxStepCircuit, err error) {
	if tree == nil || tx == nil {
		return nil, preRoot, postRoot, nil, errors.New("zk rollup: nil keys, tree, or tx")
	}
	if tx.Version != core.ProtocolVersion || tx.Type != core.TxTransfer {
		return nil, preRoot, postRoot, nil, errors.New("zk rollup: unsupported tx version or type")
	}
	zeroAddr := [crypto.AddressSize]byte{}
	if tx.From == zeroAddr || tx.To == zeroAddr {
		return nil, preRoot, postRoot, nil, errors.New("zk rollup: zero sender or recipient address")
	}
	hi, gasFee := bits.Mul64(tx.GasLimit, tx.GasPrice)
	if hi != 0 {
		return nil, preRoot, postRoot, nil, errors.New("zk rollup: gas fee overflow")
	}

	work = tree.Clone()
	preRootFr, err := work.RootScalar()
	if err != nil {
		return nil, preRoot, postRoot, nil, err
	}
	preRoot, err = CanonicalBytesFromBigInt(preRootFr)
	if err != nil {
		return nil, preRoot, postRoot, nil, err
	}

	// Step 1: Sender pre-state & update.
	senderAcct, senderSlot, err := work.GetAccount(tx.From)
	if err != nil || !senderAcct.Initialized {
		return nil, preRoot, postRoot, nil, errors.New("zk rollup: uninitialized or colliding sender")
	}
	if senderAcct.Nonce != tx.Nonce {
		return nil, preRoot, postRoot, nil, fmt.Errorf("zk rollup: invalid nonce %d (want %d)", tx.Nonce, senderAcct.Nonce)
	}
	senderSibs, err := work.WitnessSiblings(senderSlot)
	if err != nil {
		return nil, preRoot, postRoot, nil, err
	}
	isSelf := tx.From == tx.To
	debit := gasFee
	if !isSelf {
		var carry uint64
		debit, carry = bits.Add64(tx.Amount, gasFee, 0)
		if carry != 0 {
			return nil, preRoot, postRoot, nil, errors.New("zk rollup: debit overflow")
		}
	}
	if senderAcct.Balance < debit {
		return nil, preRoot, postRoot, nil, errors.New("zk rollup: insufficient sender balance")
	}
	if tx.Nonce == ^uint64(0) {
		return nil, preRoot, postRoot, nil, errors.New("zk rollup: nonce overflow")
	}
	if err := work.SetAccount(tx.From, tx.Nonce+1, senderAcct.Balance-debit); err != nil {
		return nil, preRoot, postRoot, nil, err
	}

	// Step 2: Receiver pre-state & update from midSenderRoot.
	recvAcct, recvSlot, err := work.GetAccount(tx.To)
	if err != nil {
		return nil, preRoot, postRoot, nil, err
	}
	recvSibs, err := work.WitnessSiblings(recvSlot)
	if err != nil {
		return nil, preRoot, postRoot, nil, err
	}
	recvExists := uint64(0)
	var rAddrHi, rAddrLo, rPreNonce, rPreBal *big.Int
	if recvAcct.Initialized {
		recvExists = 1
		rAddrHi, rAddrLo = AddressTo128Limbs(recvAcct.Address)
		rPreNonce = new(big.Int).SetUint64(recvAcct.Nonce)
		rPreBal = new(big.Int).SetUint64(recvAcct.Balance)
	} else {
		rAddrHi, rAddrLo = big.NewInt(0), big.NewInt(0)
		rPreNonce, rPreBal = big.NewInt(0), big.NewInt(0)
	}
	if !isSelf {
		newRBal, c2 := bits.Add64(recvAcct.Balance, tx.Amount, 0)
		if c2 != 0 {
			return nil, preRoot, postRoot, nil, errors.New("zk rollup: recipient balance overflow")
		}
		if err := work.SetAccount(tx.To, recvAcct.Nonce, newRBal); err != nil {
			return nil, preRoot, postRoot, nil, err
		}
	}

	// Step 3: FeeCollector pre-state & update from midRecvRoot.
	hasFee := gasFee > 0 && feeCollector != ([crypto.AddressSize]byte{})
	feeExists := uint64(0)
	fAddrHi, fAddrLo := big.NewInt(0), big.NewInt(0)
	fPreNonce, fPreBal := big.NewInt(0), big.NewInt(0)
	feeSibVars := zeroSiblingsVars()
	if hasFee {
		feeAcct, feeSlot, err := work.GetAccount(feeCollector)
		if err != nil {
			return nil, preRoot, postRoot, nil, err
		}
		feeSibs, err := work.WitnessSiblings(feeSlot)
		if err != nil {
			return nil, preRoot, postRoot, nil, err
		}
		feeSibVars = witnessToVars(feeSibs)
		if feeAcct.Initialized {
			feeExists = 1
			fAddrHi, fAddrLo = AddressTo128Limbs(feeAcct.Address)
			fPreNonce = new(big.Int).SetUint64(feeAcct.Nonce)
			fPreBal = new(big.Int).SetUint64(feeAcct.Balance)
		}
		newFBal, c3 := bits.Add64(feeAcct.Balance, gasFee, 0)
		if c3 != 0 {
			return nil, preRoot, postRoot, nil, errors.New("zk rollup: fee collector overflow")
		}
		if err := work.SetAccount(feeCollector, feeAcct.Nonce, newFBal); err != nil {
			return nil, preRoot, postRoot, nil, err
		}
	}

	postRootFr, err := work.RootScalar()
	if err != nil {
		return nil, preRoot, postRoot, nil, err
	}
	postRoot, err = CanonicalBytesFromBigInt(postRootFr)
	if err != nil {
		return nil, preRoot, postRoot, nil, err
	}
	txCommit, err := computeTxCommitment(tx.From, tx.To, feeCollector, tx.Nonce, tx.Amount, gasFee, tx.ChainID)
	if err != nil {
		return nil, preRoot, postRoot, nil, err
	}
	fHi, fLo := AddressTo128Limbs(tx.From)
	tHi, tLo := AddressTo128Limbs(tx.To)
	fcHi, fcLo := AddressTo128Limbs(feeCollector)

	assign = &RollupTxStepCircuit{
		PreRoot:        preRootFr,
		PostRoot:       postRootFr,
		TxCommitment:   txCommit,
		FromHi:         fHi,
		FromLo:         fLo,
		ToHi:           tHi,
		ToLo:           tLo,
		FeeColHi:       fcHi,
		FeeColLo:       fcLo,
		ChainID:        new(big.Int).SetUint64(tx.ChainID),
		TxNonce:        new(big.Int).SetUint64(tx.Nonce),
		TxAmount:       new(big.Int).SetUint64(tx.Amount),
		TxGasFee:       new(big.Int).SetUint64(gasFee),
		SenderPreNonce: new(big.Int).SetUint64(senderAcct.Nonce),
		SenderPreBal:   new(big.Int).SetUint64(senderAcct.Balance),
		SenderSiblings: witnessToVars(senderSibs),
		RecvPreAddrHi:  rAddrHi,
		RecvPreAddrLo:  rAddrLo,
		RecvPreNonce:   rPreNonce,
		RecvPreBal:     rPreBal,
		RecvExists:     recvExists,
		RecvSiblings:   witnessToVars(recvSibs),
		FeePreAddrHi:   fAddrHi,
		FeePreAddrLo:   fAddrLo,
		FeePreNonce:    fPreNonce,
		FeePreBal:      fPreBal,
		FeeExists:      feeExists,
		FeeSiblings:    feeSibVars,
	}
	return work, preRoot, postRoot, assign, nil
}
