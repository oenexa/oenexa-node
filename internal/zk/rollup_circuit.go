package zk

import (
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/std/math/bits"
)

// RollupTxStepCircuit proves one deterministic L2 transfer transition inside
// a depth-24 MiMC-BN254 Sparse Merkle Tree:
//   - PreRoot -> midSenderRoot -> midRecvRoot -> PostRoot
//   - Deterministic slot derivation Slot = MiMC(TagL2AddrSlot, AddrHi, AddrLo)[:24]
//   - Exact nonce increment, 64-bit overflow-safe debit/credit, self-transfer safety,
//     and FeeCollector settlement bound publicly to TxCommitment.
type RollupTxStepCircuit struct {
	PreRoot      frontend.Variable `gnark:",public"`
	PostRoot     frontend.Variable `gnark:",public"`
	TxCommitment frontend.Variable `gnark:",public"`

	FromHi   frontend.Variable
	FromLo   frontend.Variable
	ToHi     frontend.Variable
	ToLo     frontend.Variable
	FeeColHi frontend.Variable
	FeeColLo frontend.Variable
	ChainID  frontend.Variable
	TxNonce  frontend.Variable
	TxAmount frontend.Variable
	TxGasFee frontend.Variable

	SenderPreNonce frontend.Variable
	SenderPreBal   frontend.Variable
	SenderSiblings [RollupTreeDepth]frontend.Variable

	RecvPreAddrHi frontend.Variable
	RecvPreAddrLo frontend.Variable
	RecvPreNonce  frontend.Variable
	RecvPreBal    frontend.Variable
	RecvExists    frontend.Variable
	RecvSiblings  [RollupTreeDepth]frontend.Variable

	FeePreAddrHi frontend.Variable
	FeePreAddrLo frontend.Variable
	FeePreNonce  frontend.Variable
	FeePreBal    frontend.Variable
	FeeExists    frontend.Variable
	FeeSiblings  [RollupTreeDepth]frontend.Variable
}

func merkleOldAndNewRoots(
	api frontend.API,
	slotBits []frontend.Variable,
	siblings [RollupTreeDepth]frontend.Variable,
	oldLeaf, newLeaf frontend.Variable,
) (frontend.Variable, frontend.Variable, error) {
	currOld := oldLeaf
	currNew := newLeaf
	for d := 0; d < RollupTreeDepth; d++ {
		bit := slotBits[d]
		sib := siblings[d]

		oldL := api.Select(bit, sib, currOld)
		oldR := api.Select(bit, currOld, sib)
		nextOld, err := mimcSumCircuit(api, TagL2Merkle, oldL, oldR)
		if err != nil {
			return nil, nil, err
		}
		currOld = nextOld

		newL := api.Select(bit, sib, currNew)
		newR := api.Select(bit, currNew, sib)
		nextNew, err := mimcSumCircuit(api, TagL2Merkle, newL, newR)
		if err != nil {
			return nil, nil, err
		}
		currNew = nextNew
	}
	return currOld, currNew, nil
}

// Define declares all R1CS constraints for RollupTxStepCircuit.
func (c *RollupTxStepCircuit) Define(api frontend.API) error {
	// Enforce uint64 bounds on monetary & nonce quantities so field wraparound is impossible.
	_ = bits.ToBinary(api, c.TxNonce, bits.WithNbDigits(64))
	_ = bits.ToBinary(api, c.TxAmount, bits.WithNbDigits(64))
	_ = bits.ToBinary(api, c.TxGasFee, bits.WithNbDigits(64))
	_ = bits.ToBinary(api, c.SenderPreBal, bits.WithNbDigits(64))
	_ = bits.ToBinary(api, c.RecvPreBal, bits.WithNbDigits(64))
	_ = bits.ToBinary(api, c.FeePreBal, bits.WithNbDigits(64))
	_ = bits.ToBinary(api, c.SenderPreNonce, bits.WithNbDigits(64))
	_ = bits.ToBinary(api, c.RecvPreNonce, bits.WithNbDigits(64))
	_ = bits.ToBinary(api, c.FeePreNonce, bits.WithNbDigits(64))

	// Enforce non-zero From and To addresses (L2 transfers must target valid accounts).
	api.AssertIsEqual(api.Mul(api.IsZero(c.FromHi), api.IsZero(c.FromLo)), 0)
	api.AssertIsEqual(api.Mul(api.IsZero(c.ToHi), api.IsZero(c.ToLo)), 0)

	// 1. Bind transaction tuple directly to public TxCommitment.
	txCommit, err := mimcSumCircuit(api, TagL2Tx,
		c.FromHi, c.FromLo, c.ToHi, c.ToLo,
		c.TxNonce, c.TxAmount, c.TxGasFee,
		c.FeeColHi, c.FeeColLo, c.ChainID,
	)
	if err != nil {
		return err
	}
	api.AssertIsEqual(txCommit, c.TxCommitment)

	// 2. Step 1 — Sender debit & nonce bump (PreRoot -> midSenderRoot).
	isSelf := api.Mul(api.IsZero(api.Sub(c.FromHi, c.ToHi)), api.IsZero(api.Sub(c.FromLo, c.ToLo)))
	api.AssertIsEqual(c.SenderPreNonce, c.TxNonce)

	senderDebit := api.Select(isSelf, c.TxGasFee, api.Add(c.TxAmount, c.TxGasFee))
	senderPostBal := api.Sub(c.SenderPreBal, senderDebit)
	_ = bits.ToBinary(api, senderPostBal, bits.WithNbDigits(64)) // guarantees SenderPreBal >= senderDebit

	senderPostNonce := api.Add(c.TxNonce, 1)
	_ = bits.ToBinary(api, senderPostNonce, bits.WithNbDigits(64))

	senderPreLeaf, err := mimcSumCircuit(api, TagL2Leaf, c.FromHi, c.FromLo, c.SenderPreNonce, c.SenderPreBal)
	if err != nil {
		return err
	}
	senderPostLeaf, err := mimcSumCircuit(api, TagL2Leaf, c.FromHi, c.FromLo, senderPostNonce, senderPostBal)
	if err != nil {
		return err
	}
	senderSlotVal, err := mimcSumCircuit(api, TagL2AddrSlot, c.FromHi, c.FromLo)
	if err != nil {
		return err
	}
	senderSlotBits := bits.ToBinary(api, senderSlotVal)
	senderOldRoot, midSenderRoot, err := merkleOldAndNewRoots(
		api, senderSlotBits[:RollupTreeDepth], c.SenderSiblings, senderPreLeaf, senderPostLeaf,
	)
	if err != nil {
		return err
	}
	api.AssertIsEqual(senderOldRoot, c.PreRoot)

	// 3. Step 2 — Receiver credit (midSenderRoot -> midRecvRoot); no-op when isSelf == 1.
	api.AssertIsBoolean(c.RecvExists)
	api.AssertIsEqual(api.Mul(c.RecvExists, api.Sub(c.RecvPreAddrHi, c.ToHi)), 0)
	api.AssertIsEqual(api.Mul(c.RecvExists, api.Sub(c.RecvPreAddrLo, c.ToLo)), 0)
	notRecvExists := api.Sub(1, c.RecvExists)
	api.AssertIsEqual(api.Mul(notRecvExists, c.RecvPreAddrHi), 0)
	api.AssertIsEqual(api.Mul(notRecvExists, c.RecvPreAddrLo), 0)
	api.AssertIsEqual(api.Mul(notRecvExists, c.RecvPreNonce), 0)
	api.AssertIsEqual(api.Mul(notRecvExists, c.RecvPreBal), 0)

	recvRawLeaf, err := mimcSumCircuit(api, TagL2Leaf, c.ToHi, c.ToLo, c.RecvPreNonce, c.RecvPreBal)
	if err != nil {
		return err
	}
	recvPreLeaf := api.Select(c.RecvExists, recvRawLeaf, 0)
	recvCredit := api.Select(isSelf, 0, c.TxAmount)
	recvPostBal := api.Add(c.RecvPreBal, recvCredit)
	_ = bits.ToBinary(api, recvPostBal, bits.WithNbDigits(64))

	recvPostLeaf, err := mimcSumCircuit(api, TagL2Leaf, c.ToHi, c.ToLo, c.RecvPreNonce, recvPostBal)
	if err != nil {
		return err
	}
	recvSlotVal, err := mimcSumCircuit(api, TagL2AddrSlot, c.ToHi, c.ToLo)
	if err != nil {
		return err
	}
	recvSlotBits := bits.ToBinary(api, recvSlotVal)
	recvOldRoot, midRecvRoot, err := merkleOldAndNewRoots(
		api, recvSlotBits[:RollupTreeDepth], c.RecvSiblings, recvPreLeaf, recvPostLeaf,
	)
	if err != nil {
		return err
	}
	api.AssertIsEqual(recvOldRoot, midSenderRoot)

	// 4. Step 3 — FeeCollector credit (midRecvRoot -> PostRoot) when GasFee > 0 and FeeCollector != 0.
	feeZeroAddr := api.Mul(api.IsZero(c.FeeColHi), api.IsZero(c.FeeColLo))
	hasFee := api.Mul(api.Sub(1, feeZeroAddr), api.Sub(1, api.IsZero(c.TxGasFee)))

	api.AssertIsBoolean(c.FeeExists)
	api.AssertIsEqual(api.Mul(hasFee, api.Mul(c.FeeExists, api.Sub(c.FeePreAddrHi, c.FeeColHi))), 0)
	api.AssertIsEqual(api.Mul(hasFee, api.Mul(c.FeeExists, api.Sub(c.FeePreAddrLo, c.FeeColLo))), 0)
	notFeeExists := api.Sub(1, c.FeeExists)
	api.AssertIsEqual(api.Mul(hasFee, api.Mul(notFeeExists, c.FeePreAddrHi)), 0)
	api.AssertIsEqual(api.Mul(hasFee, api.Mul(notFeeExists, c.FeePreAddrLo)), 0)
	api.AssertIsEqual(api.Mul(hasFee, api.Mul(notFeeExists, c.FeePreNonce)), 0)
	api.AssertIsEqual(api.Mul(hasFee, api.Mul(notFeeExists, c.FeePreBal)), 0)

	feeRawLeaf, err := mimcSumCircuit(api, TagL2Leaf, c.FeeColHi, c.FeeColLo, c.FeePreNonce, c.FeePreBal)
	if err != nil {
		return err
	}
	feePreLeaf := api.Select(c.FeeExists, feeRawLeaf, 0)
	feeCredit := api.Select(hasFee, c.TxGasFee, 0)
	feePostBal := api.Add(c.FeePreBal, feeCredit)
	_ = bits.ToBinary(api, feePostBal, bits.WithNbDigits(64))

	feePostLeaf, err := mimcSumCircuit(api, TagL2Leaf, c.FeeColHi, c.FeeColLo, c.FeePreNonce, feePostBal)
	if err != nil {
		return err
	}
	feeSlotVal, err := mimcSumCircuit(api, TagL2AddrSlot, c.FeeColHi, c.FeeColLo)
	if err != nil {
		return err
	}
	feeSlotBits := bits.ToBinary(api, feeSlotVal)
	feeOldRoot, feeNewRoot, err := merkleOldAndNewRoots(
		api, feeSlotBits[:RollupTreeDepth], c.FeeSiblings, feePreLeaf, feePostLeaf,
	)
	if err != nil {
		return err
	}
	api.AssertIsEqual(api.Mul(hasFee, feeOldRoot), api.Mul(hasFee, midRecvRoot))

	finalRoot := api.Select(hasFee, feeNewRoot, midRecvRoot)
	api.AssertIsEqual(finalRoot, c.PostRoot)
	return nil
}
