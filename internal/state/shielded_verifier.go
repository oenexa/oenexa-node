package state

import (
	"crypto/subtle"
	"errors"
	"fmt"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/shielded"
)

// ZKCircuitVerifier validates an external SNARK/STARK proof bound to a shielded
// transaction and the active commitment tree root.
type ZKCircuitVerifier func(tx *core.Transaction, commitmentRoot [32]byte, zkProof []byte) error

// NewStrictShieldedVerifier constructs a ShieldedProofVerifier that enforces:
//   - TxShield: non-zero commitment, amount binding tag match, optional zkHook.
//   - TxUnshield: Merkle inclusion witness against CommitmentTreeRoot(), unspent non-zero nullifier,
//     exact value equality (witness.Value == tx.Amount), optional zkHook.
//   - TxShieldedTransfer: Merkle inclusion witness of spent commitment against CommitmentTreeRoot(),
//     unspent non-zero nullifier distinct from new commitment, optional zkHook.
func NewStrictShieldedVerifier(zkHook ZKCircuitVerifier) ShieldedProofVerifier {
	return func(st *DB, tx *core.Transaction) error {
		if st == nil || tx == nil {
			return errors.New("shielded verifier: nil state or transaction")
		}
		treeRoot := st.CommitmentTreeRoot()
		switch tx.Type {
		case core.TxShield:
			cm, tag, zkProof, err := shielded.DecodeShieldData(tx.Data)
			if err != nil {
				return err
			}
			if tx.Amount == 0 || cm == ([32]byte{}) {
				return errors.New("shielded verifier: invalid shield amount or commitment")
			}
			wantTag := shielded.ComputeValueBinding(cm, tx.Amount)
			if subtle.ConstantTimeCompare(tag[:], wantTag[:]) != 1 {
				return errors.New("shielded verifier: shield amount binding mismatch")
			}
			if zkHook != nil {
				return zkHook(tx, treeRoot, zkProof)
			}
			return nil

		case core.TxUnshield:
			w, err := shielded.DecodeUnshieldData(tx.Data)
			if err != nil {
				return err
			}
			if w.Nullifier == ([32]byte{}) || w.Commitment == ([32]byte{}) {
				return errors.New("shielded verifier: zero nullifier or commitment")
			}
			if st.HasNullifier(w.Nullifier) {
				return errors.New("shielded verifier: nullifier already spent")
			}
			if w.Root != treeRoot {
				return fmt.Errorf("shielded verifier: stale commitment root %x (current %x)", w.Root[:4], treeRoot[:4])
			}
			if !shielded.VerifyWitness(w.Commitment, w.LeafIndex, treeRoot, w.MerklePath[:]) {
				return errors.New("shielded verifier: invalid Merkle inclusion witness")
			}
			if w.Value == 0 || w.Value != tx.Amount {
				return errors.New("shielded verifier: unshield amount mismatch")
			}
			if zkHook != nil {
				return zkHook(tx, treeRoot, w.ZKProof)
			}
			return nil

		case core.TxShieldedTransfer:
			if tx.Amount != 0 {
				return errors.New("shielded verifier: shielded transfer tx.Amount must be 0")
			}
			w, err := shielded.DecodeTransferData(tx.Data)
			if err != nil {
				return err
			}
			if w.Nullifier == ([32]byte{}) || w.NewCommitment == ([32]byte{}) || w.Commitment == ([32]byte{}) {
				return errors.New("shielded verifier: zero nullifier or commitment in transfer")
			}
			if w.Nullifier == w.NewCommitment || w.NewCommitment == w.Commitment {
				return errors.New("shielded verifier: duplicate commitment/nullifier in transfer")
			}
			if st.HasNullifier(w.Nullifier) {
				return errors.New("shielded verifier: transfer nullifier already spent")
			}
			if w.Root != treeRoot {
				return fmt.Errorf("shielded verifier: stale transfer commitment root %x (current %x)", w.Root[:4], treeRoot[:4])
			}
			if !shielded.VerifyWitness(w.Commitment, w.LeafIndex, treeRoot, w.MerklePath[:]) {
				return errors.New("shielded verifier: invalid transfer Merkle inclusion witness")
			}
			if zkHook != nil {
				return zkHook(tx, treeRoot, w.ZKProof)
			}
			return nil

		default:
			return fmt.Errorf("shielded verifier: unsupported tx type 0x%02x", tx.Type)
		}
	}
}
