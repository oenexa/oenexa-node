package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/shielded"
	"github.com/oenexa/oenexa/internal/zk"
)

func parseCanonicalScalarHex(hexStr, label string) (*big.Int, error) {
	clean := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(hexStr), "0x"), "0X")
	raw, err := hex.DecodeString(clean)
	if err != nil || len(raw) != 32 {
		return nil, fmt.Errorf("%s must be a 32-byte hex scalar", label)
	}
	var b [32]byte
	copy(b[:], raw)
	v, err := zk.Bytes32ToCanonicalFr(b)
	if err != nil || v.Sign() == 0 {
		return nil, fmt.Errorf("invalid non-zero %s canonical scalar", label)
	}
	return v, nil
}

func resolveActiveChainID() uint64 {
	if res, err := rpcCall(flagRPCAddr, "onxc_chainInfo", nil); err == nil {
		if cid := extractUint64(res, "chain_id"); cid > 0 {
			return cid
		}
	}
	if cfg, err := loadConfig(); err == nil && cfg.Chain.NetworkID > 0 {
		return uint64(cfg.Chain.NetworkID)
	}
	return core.ChainID
}

func decode32Hex(hexStr, label string) ([32]byte, error) {
	var out [32]byte
	clean := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(hexStr), "0x"), "0X")
	raw, err := hex.DecodeString(clean)
	if err != nil || len(raw) != 32 {
		return out, fmt.Errorf("invalid 32-byte hex for %s", label)
	}
	copy(out[:], raw)
	return out, nil
}

func fetchShieldedWitnessRPC(endpoint string, hasIdx bool, leafIdx uint32, cm [32]byte) (
	idx uint32, root [32]byte, path [shielded.TreeDepth][32]byte, err error,
) {
	var param interface{}
	if hasIdx {
		param = leafIdx
	} else {
		param = crypto.ToHex(cm)
	}
	res, err := rpcCall(endpoint, "onxc_getShieldedWitness", []interface{}{param})
	if err != nil {
		return 0, root, path, fmt.Errorf("query onxc_getShieldedWitness: %w", err)
	}
	idx64 := extractUint64(res, "leaf_index")
	if idx64 > uint64(^uint32(0)) {
		return 0, root, path, fmt.Errorf("rpc returned overflowing leaf_index %d", idx64)
	}
	idx = uint32(idx64) // #nosec G115 -- guarded by idx64 <= MaxUint32
	root, err = decode32Hex(extractString(res, "tree_root"), "tree_root")
	if err != nil {
		return 0, root, path, err
	}
	rawPath, ok := res["merkle_path"].([]interface{})
	if !ok || len(rawPath) != shielded.TreeDepth {
		return 0, root, path, errors.New("invalid merkle_path length from RPC")
	}
	for i, item := range rawPath {
		s, ok := item.(string)
		if !ok {
			return 0, root, path, fmt.Errorf("non-string merkle_path[%d]", i)
		}
		node, nErr := decode32Hex(s, fmt.Sprintf("merkle_path[%d]", i))
		if nErr != nil {
			return 0, root, path, nErr
		}
		path[i] = node
	}
	return idx, root, path, nil
}

func deriveNoteSecrets(privKey []byte, rhoHex, rcmHex string) (sk, ownerHash, rho, rcm *big.Int, err error) {
	sk, err = zk.SecretScalarFromBytes(privKey)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	ownerHash, err = zk.OwnerHashFromSpendingKey(sk)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if strings.TrimSpace(rhoHex) != "" {
		rho, err = parseCanonicalScalarHex(rhoHex, "--rho")
	} else {
		rho, err = zk.RandomCanonicalScalar()
	}
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if strings.TrimSpace(rcmHex) != "" {
		rcm, err = parseCanonicalScalarHex(rcmHex, "--rcm")
	} else {
		rcm, err = zk.RandomCanonicalScalar()
	}
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return sk, ownerHash, rho, rcm, nil
}

func executeZKShield(cmd *cobra.Command, w *crypto.Wallet) error {
	keys, err := zk.LoadShieldedKeys(flagWalletZKDir, flagWalletZKSHA3)
	if err != nil {
		return fmt.Errorf("load zk proving keys: %w", err)
	}
	_, ownerHash, rho, rcm, err := deriveNoteSecrets(w.PrivateKey, flagShieldRho, flagShieldRcm)
	if err != nil {
		return err
	}
	chainID := resolveActiveChainID()
	nonce := resolveTxNonce(cmd, flagShieldNonce, w.Address)
	baseFee := resolveTxBaseFee()

	cm, proof, err := zk.ProveShield(keys, flagShieldAmount, w.Address, chainID, ownerHash, rho, rcm)
	if err != nil {
		return fmt.Errorf("prove TxShield: %w", err)
	}
	payload, err := shielded.EncodeShieldData(cm, flagShieldAmount, proof)
	if err != nil {
		return err
	}
	tx := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   chainID,
		Type:      core.TxShield,
		Nonce:     nonce,
		From:      w.Address,
		Amount:    flagShieldAmount,
		GasLimit:  core.GasShield,
		GasPrice:  baseFee,
		Timestamp: time.Now().UnixNano(),
		PublicKey: w.PublicKey,
		Data:      payload,
	}
	txHash, err := signAndBroadcastTx(w, tx)
	if err != nil {
		return err
	}
	rhoB, _ := zk.CanonicalBytesFromBigInt(rho)
	rcmB, _ := zk.CanonicalBytesFromBigInt(rcm)
	fmt.Printf("✓ ZK Groth16 Shield transaction broadcast\n")
	fmt.Printf("  Hash       : %s\n", txHash)
	fmt.Printf("  Commitment : 0x%x\n", cm)
	fmt.Printf("  Rho        : 0x%x\n", rhoB)
	fmt.Printf("  Rcm        : 0x%x\n", rcmB)
	fmt.Printf("  Amt        : %d nano-ONXC (%g ONXC)\n", flagShieldAmount, float64(flagShieldAmount)/float64(core.OneONXC))
	return nil
}

func executeZKUnshield(cmd *cobra.Command, w *crypto.Wallet, toAddr [crypto.AddressSize]byte) error {
	if strings.TrimSpace(flagShieldRho) == "" || strings.TrimSpace(flagShieldRcm) == "" {
		return errors.New("--rho and --rcm are required when using --zk-dir on unshield")
	}
	keys, err := zk.LoadShieldedKeys(flagWalletZKDir, flagWalletZKSHA3)
	if err != nil {
		return fmt.Errorf("load zk proving keys: %w", err)
	}
	sk, ownerHash, rho, rcm, err := deriveNoteSecrets(w.PrivateKey, flagShieldRho, flagShieldRcm)
	if err != nil {
		return err
	}
	cm, err := zk.ComputeShieldedNoteCommitment(flagShieldAmount, ownerHash, rho, rcm)
	if err != nil {
		return err
	}
	hasIdx := cmd != nil && cmd.Flags().Changed("leaf-index")
	leafIdx, root, merklePath, err := fetchShieldedWitnessRPC(flagRPCAddr, hasIdx, flagShieldLeafIndex, cm)
	if err != nil {
		return err
	}
	chainID := resolveActiveChainID()
	nonce := resolveTxNonce(cmd, flagShieldNonce, w.Address)
	baseFee := resolveTxBaseFee()

	_, nf, proof, err := zk.ProveUnshield(keys, sk, rho, rcm, flagShieldAmount, root, toAddr, chainID)
	if err != nil {
		return fmt.Errorf("prove TxUnshield: %w", err)
	}
	payload, err := shielded.EncodeUnshieldData(&shielded.UnshieldWitness{
		Nullifier:  nf,
		Commitment: cm,
		LeafIndex:  leafIdx,
		Root:       root,
		MerklePath: merklePath,
		Value:      flagShieldAmount,
		ZKProof:    proof,
	})
	if err != nil {
		return err
	}
	tx := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   chainID,
		Type:      core.TxUnshield,
		Nonce:     nonce,
		From:      w.Address,
		To:        toAddr,
		Amount:    flagShieldAmount,
		GasLimit:  core.GasUnshield,
		GasPrice:  baseFee,
		Timestamp: time.Now().UnixNano(),
		PublicKey: w.PublicKey,
		Data:      payload,
	}
	txHash, err := signAndBroadcastTx(w, tx)
	if err != nil {
		return err
	}
	fmt.Printf("✓ ZK Groth16 Unshield transaction broadcast\n")
	fmt.Printf("  Hash      : %s\n", txHash)
	fmt.Printf("  To        : %s\n", crypto.AddressToHex(toAddr))
	fmt.Printf("  Nullifier : 0x%x\n", nf)
	fmt.Printf("  Amt       : %d nano-ONXC (%g ONXC)\n", flagShieldAmount, float64(flagShieldAmount)/float64(core.OneONXC))
	return nil
}

func executeZKShieldedTransfer(cmd *cobra.Command, w *crypto.Wallet) error {
	if flagWalletZKDir == "" {
		return errors.New("--zk-dir is required for shielded-transfer")
	}
	if flagShieldAmount == 0 {
		return errors.New("--amount must be > 0 (in nano-ONXC)")
	}
	if strings.TrimSpace(flagShieldRho) == "" || strings.TrimSpace(flagShieldRcm) == "" {
		return errors.New("--rho and --rcm are required for the input note")
	}
	keys, err := zk.LoadShieldedKeys(flagWalletZKDir, flagWalletZKSHA3)
	if err != nil {
		return fmt.Errorf("load zk proving keys: %w", err)
	}
	sk, inOwnerHash, inRho, inRcm, err := deriveNoteSecrets(w.PrivateKey, flagShieldRho, flagShieldRcm)
	if err != nil {
		return err
	}
	outOwnerHash := inOwnerHash
	if strings.TrimSpace(flagShieldRecvOwner) != "" {
		outOwnerHash, err = parseCanonicalScalarHex(flagShieldRecvOwner, "--recipient-owner")
		if err != nil {
			return err
		}
	}
	outRho, err := zk.RandomCanonicalScalar()
	if err != nil {
		return err
	}
	outRcm, err := zk.RandomCanonicalScalar()
	if err != nil {
		return err
	}

	inCm, err := zk.ComputeShieldedNoteCommitment(flagShieldAmount, inOwnerHash, inRho, inRcm)
	if err != nil {
		return err
	}
	hasIdx := cmd != nil && cmd.Flags().Changed("leaf-index")
	leafIdx, root, merklePath, err := fetchShieldedWitnessRPC(flagRPCAddr, hasIdx, flagShieldLeafIndex, inCm)
	if err != nil {
		return err
	}
	chainID := resolveActiveChainID()
	nonce := resolveTxNonce(cmd, flagShieldNonce, w.Address)
	baseFee := resolveTxBaseFee()

	_, nf, outCm, proof, err := zk.ProveShieldedTransfer(
		keys, sk, flagShieldAmount, inRho, inRcm, outOwnerHash, outRho, outRcm, root, chainID,
	)
	if err != nil {
		return fmt.Errorf("prove TxShieldedTransfer: %w", err)
	}
	payload, err := shielded.EncodeTransferData(&shielded.TransferWitness{
		Nullifier:     nf,
		NewCommitment: outCm,
		Commitment:    inCm,
		LeafIndex:     leafIdx,
		Root:          root,
		MerklePath:    merklePath,
		ZKProof:       proof,
	})
	if err != nil {
		return err
	}
	tx := &core.Transaction{
		Version:   core.ProtocolVersion,
		ChainID:   chainID,
		Type:      core.TxShieldedTransfer,
		Nonce:     nonce,
		From:      w.Address,
		GasLimit:  core.GasShieldedTransfer,
		GasPrice:  baseFee,
		Timestamp: time.Now().UnixNano(),
		PublicKey: w.PublicKey,
		Data:      payload,
	}
	txHash, err := signAndBroadcastTx(w, tx)
	if err != nil {
		return err
	}
	outRhoB, _ := zk.CanonicalBytesFromBigInt(outRho)
	outRcmB, _ := zk.CanonicalBytesFromBigInt(outRcm)
	fmt.Printf("✓ ZK Groth16 ShieldedTransfer transaction broadcast\n")
	fmt.Printf("  Hash           : %s\n", txHash)
	fmt.Printf("  Nullifier      : 0x%x\n", nf)
	fmt.Printf("  NewCommitment  : 0x%x\n", outCm)
	fmt.Printf("  OutRho         : 0x%x\n", outRhoB)
	fmt.Printf("  OutRcm         : 0x%x\n", outRcmB)
	return nil
}
