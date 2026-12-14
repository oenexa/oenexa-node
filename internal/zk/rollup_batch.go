package zk

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/consensys/gnark/backend/groth16"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// ProveRollupBatch atomically proves all L2 transactions against a snapshot of tree,
// committing updates into tree only if every Groth16 transition proof succeeds.
func ProveRollupBatch(
	keys *RollupKeys,
	tree *ZKStateTree,
	feeCollector [crypto.AddressSize]byte,
	txs []*core.Transaction,
) (preRoot, postRoot [32]byte, proofBytes []byte, err error) {
	if keys == nil || keys.CS == nil || keys.PK == nil || tree == nil {
		return preRoot, postRoot, nil, errors.New("zk rollup: nil keys or state tree")
	}
	if len(txs) > MaxRollupChunkProofs {
		return preRoot, postRoot, nil, fmt.Errorf("zk rollup: tx count %d exceeds %d", len(txs), MaxRollupChunkProofs)
	}

	work := tree.Clone()
	preRoot, err = work.Root()
	if err != nil {
		return preRoot, postRoot, nil, err
	}
	roots := make([][32]byte, 0, len(txs)+1)
	roots = append(roots, preRoot)
	proofs := make([][]byte, 0, len(txs))

	for i, tx := range txs {
		sPre, sPost, p, stepErr := ProveRollupStep(keys, work, tx, feeCollector)
		if stepErr != nil {
			return preRoot, postRoot, nil, fmt.Errorf("zk rollup tx %d: %w", i, stepErr)
		}
		if sPre != roots[len(roots)-1] {
			return preRoot, postRoot, nil, errors.New("zk rollup: internal root chain discontinuity")
		}
		roots = append(roots, sPost)
		proofs = append(proofs, p)
	}

	postRoot = roots[len(roots)-1]
	proofBytes, err = EncodeRollupBatchProof(roots, proofs)
	if err != nil {
		return preRoot, postRoot, nil, err
	}
	tree.replaceFrom(work)
	return preRoot, postRoot, proofBytes, nil
}

// VerifyRollupBatch cryptographically verifies an "ONXRB1" Groth16 rollup batch proof
// linking preRoot to postRoot across all executed transactions and feeCollector.
func VerifyRollupBatch(
	vk groth16.VerifyingKey,
	preRoot, postRoot [32]byte,
	feeCollector [crypto.AddressSize]byte,
	txs []*core.Transaction,
	proofBytes []byte,
) error {
	if vk == nil {
		return errors.New("zk rollup verifier: nil verifying key")
	}
	if len(txs) > MaxRollupChunkProofs {
		return fmt.Errorf("zk rollup verifier: tx count %d exceeds %d", len(txs), MaxRollupChunkProofs)
	}
	roots, proofs, err := DecodeRollupBatchProof(proofBytes)
	if err != nil {
		return err
	}
	if len(proofs) != len(txs) || len(roots) != len(txs)+1 {
		return fmt.Errorf("zk rollup verifier: proof count %d does not match batch tx count %d", len(proofs), len(txs))
	}
	if roots[0] != preRoot || roots[len(roots)-1] != postRoot {
		return errors.New("zk rollup verifier: pre/post root boundary mismatch")
	}
	if len(txs) == 0 {
		if preRoot != postRoot {
			return errors.New("zk rollup verifier: empty batch cannot mutate state root")
		}
		_, err := Bytes32ToCanonicalFr(preRoot)
		return err
	}

	parsedRoots := make([]*RollupTxStepCircuit, len(txs))
	prevFr, err := Bytes32ToCanonicalFr(roots[0])
	if err != nil {
		return fmt.Errorf("zk rollup verifier: root[0]: %w", err)
	}
	for i, tx := range txs {
		if tx == nil {
			return fmt.Errorf("zk rollup verifier: nil tx at index %d", i)
		}
		if tx.Version != core.ProtocolVersion || tx.Type != core.TxTransfer {
			return fmt.Errorf("zk rollup verifier: invalid tx version/type at index %d", i)
		}
		zeroAddr := [crypto.AddressSize]byte{}
		if tx.From == zeroAddr || tx.To == zeroAddr {
			return fmt.Errorf("zk rollup verifier: zero sender or recipient address at tx %d", i)
		}
		hi, gasFee := bits.Mul64(tx.GasLimit, tx.GasPrice)
		if hi != 0 {
			return fmt.Errorf("zk rollup verifier: gas fee overflow at tx %d", i)
		}
		nextFr, rErr := Bytes32ToCanonicalFr(roots[i+1])
		if rErr != nil {
			return fmt.Errorf("zk rollup verifier: root[%d]: %w", i+1, rErr)
		}
		txCommit, cErr := computeTxCommitment(tx.From, tx.To, feeCollector, tx.Nonce, tx.Amount, gasFee, tx.ChainID)
		if cErr != nil {
			return fmt.Errorf("zk rollup verifier: tx[%d] commitment: %w", i, cErr)
		}
		parsedRoots[i] = &RollupTxStepCircuit{
			PreRoot:      prevFr,
			PostRoot:     nextFr,
			TxCommitment: txCommit,
		}
		prevFr = nextFr
	}

	for i, pub := range parsedRoots {
		if err := verifyPublicAssignment(vk, pub, proofs[i]); err != nil {
			return fmt.Errorf("zk rollup verifier: tx %d invalid Groth16 proof: %w", i, err)
		}
	}
	return nil
}
