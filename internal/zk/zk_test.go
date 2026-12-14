package zk

import (
	"math/big"
	"testing"

	"github.com/consensys/gnark-crypto/ecc"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/shielded"
)

func TestZK_ShieldedGroth16LifecycleAndTamperResistance(t *testing.T) {
	keys, err := SetupDevShieldedKeys()
	if err != nil {
		t.Fatalf("SetupDevShieldedKeys: %v", err)
	}

	dir := t.TempDir()
	if err := keys.VK.SaveDir(dir); err != nil {
		t.Fatalf("SaveDir: %v", err)
	}
	digestHex, err := keys.VK.DigestHex()
	if err != nil {
		t.Fatalf("DigestHex: %v", err)
	}
	loadedVK, err := LoadShieldedVerifyingKeys(dir, digestHex)
	if err != nil {
		t.Fatalf("LoadShieldedVerifyingKeys: %v", err)
	}
	if _, err := LoadShieldedVerifyingKeys(dir, "0000000000000000000000000000000000000000000000000000000000000000"); err == nil {
		t.Fatal("expected verifying key digest mismatch to fail closed")
	}

	verifier := NewShieldedZKVerifier(loadedVK)

	alice, _ := crypto.NewWallet()
	bob, _ := crypto.NewWallet()
	aliceSK, err := SecretScalarFromBytes(alice.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	aliceOwner, err := OwnerHashFromSpendingKey(aliceSK)
	if err != nil {
		t.Fatal(err)
	}
	bobSK, _ := SecretScalarFromBytes(bob.PrivateKey)
	bobOwner, _ := OwnerHashFromSpendingKey(bobSK)

	rho1, _ := RandomCanonicalScalar()
	rcm1, _ := RandomCanonicalScalar()
	tree := shielded.NewNoteCommitmentTree()

	// 1. TxShield proof & tamper checks.
	cm1, shieldProof, err := ProveShield(keys, 1000, alice.Address, core.ChainID, aliceOwner, rho1, rcm1)
	if err != nil {
		t.Fatalf("ProveShield: %v", err)
	}
	sData, err := shielded.EncodeShieldData(cm1, 1000, shieldProof)
	if err != nil {
		t.Fatal(err)
	}
	txShield := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShield,
		Nonce: 0, From: alice.Address, Amount: 1000,
		GasLimit: core.GasShield, GasPrice: core.MinGasPrice, Data: sData,
	}
	if err := verifier(txShield, tree.Root(), shieldProof); err != nil {
		t.Fatalf("verify valid TxShield failed: %v", err)
	}

	// Tampered sender / chainID / amount must fail.
	badChainShield := *txShield
	badChainShield.ChainID = core.ChainID + 1
	if err := verifier(&badChainShield, tree.Root(), shieldProof); err == nil {
		t.Fatal("expected wrong ChainID on TxShield to fail Groth16 verification")
	}

	// Full Proving+Verifying bundle roundtrip preserves proving & digest checks cleanly.
	if err := keys.SaveBundleDir(dir); err != nil {
		t.Fatalf("SaveBundleDir: %v", err)
	}
	if _, err := LoadShieldedKeys(dir, "1111111111111111111111111111111111111111111111111111111111111111"); err == nil {
		t.Fatal("expected LoadShieldedKeys digest mismatch to fail closed")
	}
	reloadedKeys, err := LoadShieldedKeys(dir, digestHex)
	if err != nil {
		t.Fatalf("LoadShieldedKeys: %v", err)
	}
	cmReloaded, pReloaded, err := ProveShield(reloadedKeys, 1000, alice.Address, core.ChainID, aliceOwner, rho1, rcm1)
	if err != nil || cmReloaded != cm1 {
		t.Fatalf("reloaded ProveShield failed: err=%v", err)
	}
	sReloadedData, _ := shielded.EncodeShieldData(cmReloaded, 1000, pReloaded)
	txReloaded := *txShield
	txReloaded.Data = sReloadedData
	if err := verifier(&txReloaded, tree.Root(), pReloaded); err != nil {
		t.Fatalf("expected proof from reloaded PK bundle to verify: %v", err)
	}
	badSenderShield := *txShield
	badSenderShield.From = bob.Address
	if err := verifier(&badSenderShield, tree.Root(), shieldProof); err == nil {
		t.Fatal("expected wrong Sender on TxShield to fail Groth16 verification")
	}

	leafIdx, err := tree.Append(cm1)
	if err != nil {
		t.Fatal(err)
	}
	path1Slice, _ := tree.Witness(leafIdx)
	var path1 [shielded.TreeDepth][32]byte
	copy(path1[:], path1Slice)
	root1 := tree.Root()

	// 2. TxShieldedTransfer (private hidden amount 1000 -> 1000 for Bob).
	outRho, _ := RandomCanonicalScalar()
	outRcm, _ := RandomCanonicalScalar()
	inCm, nf1, outCm, transferProof, err := ProveShieldedTransfer(
		keys, aliceSK, 1000, rho1, rcm1, bobOwner, outRho, outRcm, root1, core.ChainID,
	)
	if err != nil || inCm != cm1 {
		t.Fatalf("ProveShieldedTransfer: err=%v inCmMatch=%v", err, inCm == cm1)
	}
	tData, err := shielded.EncodeTransferData(&shielded.TransferWitness{
		Nullifier:     nf1,
		NewCommitment: outCm,
		Commitment:    cm1,
		LeafIndex:     leafIdx,
		Root:          root1,
		MerklePath:    path1,
		ZKProof:       transferProof,
	})
	if err != nil {
		t.Fatal(err)
	}
	txTransfer := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxShieldedTransfer,
		Nonce: 1, From: alice.Address, GasLimit: core.GasShieldedTransfer, GasPrice: core.MinGasPrice,
		Data: tData,
	}
	if err := verifier(txTransfer, root1, transferProof); err != nil {
		t.Fatalf("verify valid TxShieldedTransfer failed: %v", err)
	}

	// Non-zero transparent Amount on TxShieldedTransfer must be rejected.
	badAmtTransfer := *txTransfer
	badAmtTransfer.Amount = 1
	if err := verifier(&badAmtTransfer, root1, transferProof); err == nil {
		t.Fatal("expected non-zero Amount on TxShieldedTransfer to fail")
	}

	// 3. TxUnshield of Bob's received note (including modular-alias nf + Fr malleability check).
	idx2, _ := tree.Append(outCm)
	path2Slice, _ := tree.Witness(idx2)
	var path2 [shielded.TreeDepth][32]byte
	copy(path2[:], path2Slice)
	root2 := tree.Root()

	uCm, nf2, unshieldProof, err := ProveUnshield(keys, bobSK, outRho, outRcm, 1000, root2, bob.Address, core.ChainID)
	if err != nil || uCm != outCm {
		t.Fatalf("ProveUnshield: err=%v match=%v", err, uCm == outCm)
	}
	uData, err := shielded.EncodeUnshieldData(&shielded.UnshieldWitness{
		Nullifier:  nf2,
		Commitment: outCm,
		LeafIndex:  idx2,
		Root:       root2,
		MerklePath: path2,
		Value:      1000,
		ZKProof:    unshieldProof,
	})
	if err != nil {
		t.Fatal(err)
	}
	txUnshield := &core.Transaction{
		Version: 1, ChainID: core.ChainID, Type: core.TxUnshield,
		Nonce: 0, From: alice.Address, To: bob.Address, Amount: 1000,
		GasLimit: core.GasUnshield, GasPrice: core.MinGasPrice, Data: uData,
	}
	if err := verifier(txUnshield, root2, unshieldProof); err != nil {
		t.Fatalf("verify valid TxUnshield failed: %v", err)
	}

	// Redirecting withdrawal recipient to Alice or claiming inflated amount must fail.
	redirectUnshield := *txUnshield
	redirectUnshield.To = alice.Address
	if err := verifier(&redirectUnshield, root2, unshieldProof); err == nil {
		t.Fatal("expected recipient redirect attack to fail verification")
	}
	inflatedUnshield := *txUnshield
	inflatedUnshield.Amount = 2000
	if err := verifier(&inflatedUnshield, root2, unshieldProof); err == nil {
		t.Fatal("expected inflated amount attack to fail verification")
	}

	// Canonical field check blocks nf + r double-spend aliasing.
	nfPlusR := new(big.Int).Add(new(big.Int).SetBytes(nf2[:]), ecc.BN254.ScalarField())
	var aliasBytes [32]byte
	nfPlusR.FillBytes(aliasBytes[:])
	aliasData, _ := shielded.EncodeUnshieldData(&shielded.UnshieldWitness{
		Nullifier: aliasBytes, Commitment: outCm, LeafIndex: idx2, Root: root2, MerklePath: path2, Value: 1000, ZKProof: unshieldProof,
	})
	aliasTx := *txUnshield
	aliasTx.Data = aliasData
	if err := verifier(&aliasTx, root2, unshieldProof); err == nil {
		t.Fatal("expected modular-aliased nullifier (nf + r) to be rejected by canonical check")
	}
}

func TestZK_RollupGroth16LifecycleAndFraudRejection(t *testing.T) {
	keys, err := SetupDevRollupKeys()
	if err != nil {
		t.Fatalf("SetupDevRollupKeys: %v", err)
	}
	dir := t.TempDir()
	digestHex, err := SaveRollupVKDir(dir, keys.VK)
	if err != nil {
		t.Fatalf("SaveRollupVKDir: %v", err)
	}
	vk, err := LoadRollupVerifyingKey(dir, digestHex)
	if err != nil {
		t.Fatalf("LoadRollupVerifyingKey: %v", err)
	}
	if _, err := LoadRollupVerifyingKey(dir, "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"); err == nil {
		t.Fatal("expected rollup VK digest mismatch to fail closed")
	}

	alice, _ := crypto.NewWallet()
	bob, _ := crypto.NewWallet()
	collector, _ := crypto.NewWallet()

	tree := NewZKStateTree()
	if err := tree.SetAccount(alice.Address, 0, 5000); err != nil {
		t.Fatal(err)
	}

	mkTx := func(w *crypto.Wallet, to [crypto.AddressSize]byte, nonce, amount, gasLimit, gasPrice uint64) *core.Transaction {
		tx := &core.Transaction{
			Version: core.ProtocolVersion, ChainID: core.ChainID, Type: core.TxTransfer,
			Nonce: nonce, From: w.Address, To: to,
			Amount: amount, GasLimit: gasLimit, GasPrice: gasPrice,
			Timestamp: 123456789, PublicKey: w.PublicKey,
		}
		_ = tx.Sign(w.PrivateKey)
		return tx
	}

	// Cover: (0) fresh recv + fresh feeCollector, (1) self-transfer with fee, (2) To == FeeCollector aliasing.
	tx0 := mkTx(alice, bob.Address, 0, 1000, 10, 5)    // alice:5000->3950, bob:0->1000, col:0->50
	tx1 := mkTx(alice, alice.Address, 1, 500, 10, 5)   // alice:3950->3900, col:50->100
	tx2 := mkTx(bob, collector.Address, 0, 200, 10, 5) // bob:1000->750, col:100->350
	txs := []*core.Transaction{tx0, tx1, tx2}

	preRoot, postRoot, proofBytes, err := ProveRollupBatch(keys, tree, collector.Address, txs)
	if err != nil {
		t.Fatalf("ProveRollupBatch: %v", err)
	}

	aliceAcct, _, _ := tree.GetAccount(alice.Address)
	bobAcct, _, _ := tree.GetAccount(bob.Address)
	colAcct, _, _ := tree.GetAccount(collector.Address)
	if aliceAcct.Balance != 3900 || aliceAcct.Nonce != 2 || bobAcct.Balance != 750 || bobAcct.Nonce != 1 || colAcct.Balance != 350 {
		t.Fatalf("unexpected L2 balances: alice=(%d,%d) bob=(%d,%d) col=%d",
			aliceAcct.Nonce, aliceAcct.Balance, bobAcct.Nonce, bobAcct.Balance, colAcct.Balance)
	}

	if err := VerifyRollupBatch(vk, preRoot, postRoot, collector.Address, txs, proofBytes); err != nil {
		t.Fatalf("VerifyRollupBatch failed on valid batch: %v", err)
	}

	// Fraudulent mutations must fail verification.
	forgedRoot := postRoot
	forgedRoot[31] ^= 0x01
	if err := VerifyRollupBatch(vk, preRoot, forgedRoot, collector.Address, txs, proofBytes); err == nil {
		t.Fatal("expected forged PostRoot to fail VerifyRollupBatch")
	}
	if err := VerifyRollupBatch(vk, preRoot, postRoot, bob.Address, txs, proofBytes); err == nil {
		t.Fatal("expected substituted FeeCollector to fail VerifyRollupBatch")
	}
	if err := VerifyRollupBatch(vk, preRoot, postRoot, collector.Address, []*core.Transaction{tx0, tx2, tx1}, proofBytes); err == nil {
		t.Fatal("expected reordered transactions to fail VerifyRollupBatch")
	}

	// Atomic rollback on failing tx (insufficient funds).
	snapRoot, _ := tree.Root()
	badTx := mkTx(alice, bob.Address, 2, 9_999_999, 10, 5)
	if _, _, _, err := ProveRollupBatch(keys, tree, collector.Address, []*core.Transaction{badTx}); err == nil {
		t.Fatal("expected insufficient-balance ProveRollupBatch to fail")
	}
	afterRoot, _ := tree.Root()
	if afterRoot != snapRoot {
		t.Fatal("failed ProveRollupBatch mutated tree state")
	}

	// Zero-fee (hasFee == 0), From == FeeCollector aliasing, and 0-tx empty batch edge cases.
	zeroFeeTx := mkTx(alice, bob.Address, 2, 100, 0, 0)
	pre0, post0, p0, err := ProveRollupBatch(keys, tree, collector.Address, []*core.Transaction{zeroFeeTx})
	if err != nil {
		t.Fatalf("zero-fee ProveRollupBatch: %v", err)
	}
	if err := VerifyRollupBatch(vk, pre0, post0, collector.Address, []*core.Transaction{zeroFeeTx}, p0); err != nil {
		t.Fatalf("zero-fee VerifyRollupBatch: %v", err)
	}

	selfCollectorTx := mkTx(bob, collector.Address, 1, 100, 10, 5)
	// Test From == FeeCollector specifically by paying fees back to sender (bob):
	preFC, postFC, pFC, err := ProveRollupBatch(keys, tree, bob.Address, []*core.Transaction{selfCollectorTx})
	if err != nil {
		t.Fatalf("From==FeeCollector ProveRollupBatch: %v", err)
	}
	if err := VerifyRollupBatch(vk, preFC, postFC, bob.Address, []*core.Transaction{selfCollectorTx}, pFC); err != nil {
		t.Fatalf("From==FeeCollector VerifyRollupBatch: %v", err)
	}

	emptyPre, emptyPost, emptyProof, err := ProveRollupBatch(keys, tree, collector.Address, nil)
	if err != nil || emptyPre != emptyPost {
		t.Fatalf("empty ProveRollupBatch: err=%v same=%v", err, emptyPre == emptyPost)
	}
	if err := VerifyRollupBatch(vk, emptyPre, emptyPost, collector.Address, nil, emptyProof); err != nil {
		t.Fatalf("empty VerifyRollupBatch failed: %v", err)
	}
	badEmptyPost := emptyPre
	badEmptyPost[0] ^= 0xff
	if err := VerifyRollupBatch(vk, emptyPre, badEmptyPost, collector.Address, nil, emptyProof); err == nil {
		t.Fatal("expected empty batch claiming state mutation to fail")
	}
}
