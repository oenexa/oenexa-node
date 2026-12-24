// Package main provides the browser WebAssembly bridge reusing ONX Chain's native
// ML-DSA-65, Argon2id keystore, and canonical gob transaction serialization.
package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
)

const (
	minKeystorePasswordLen = 8
	maxTransferMemoBytes   = 256
)

// CreateWalletOutput represents a newly generated encrypted ONXC keystore bundle.
type CreateWalletOutput struct {
	Address      string `json:"address"`
	PublicKeyHex string `json:"publicKeyHex"`
	BackupPhrase string `json:"backupPhrase"`
	KeystoreJSON string `json:"keystoreJson"`
}

// RecoverWalletOutput represents a recovered encrypted ONXC keystore bundle.
type RecoverWalletOutput struct {
	Address      string `json:"address"`
	PublicKeyHex string `json:"publicKeyHex"`
	KeystoreJSON string `json:"keystoreJson"`
}

// UnlockWalletOutput returns non-secret wallet metadata verified by decryption.
type UnlockWalletOutput struct {
	Address      string `json:"address"`
	PublicKeyHex string `json:"publicKeyHex"`
}

// SignTxRequest contains transaction parameters sealed client-side with an encrypted keystore.
type SignTxRequest struct {
	TxType       string `json:"txType"`
	KeystoreJSON string `json:"keystoreJson"`
	Password     string `json:"password"`
	To           string `json:"to"`
	AmountNano   string `json:"amountNano"`
	Nonce        uint64 `json:"nonce"`
	GasPrice     uint64 `json:"gasPrice"`
	ChainID      uint64 `json:"chainId"`
	Memo         string `json:"memo,omitempty"`
	DataHex      string `json:"dataHex,omitempty"`
}

// SignTxOutput contains the signed gob-encoded payload ready for onxc_sendRawTransaction.
type SignTxOutput struct {
	TxHash     string `json:"txHash"`
	RawTxHex   string `json:"rawTxHex"`
	From       string `json:"from"`
	To         string `json:"to"`
	AmountNano string `json:"amountNano"`
	Nonce      uint64 `json:"nonce"`
	GasLimit   uint64 `json:"gasLimit"`
	GasPrice   uint64 `json:"gasPrice"`
	ChainID    uint64 `json:"chainId"`
}

var txSpecMap = map[string]struct {
	txType   core.TxType
	gasLimit uint64
}{
	"":         {txType: core.TxTransfer, gasLimit: core.GasTransfer},
	"transfer": {txType: core.TxTransfer, gasLimit: core.GasTransfer},
	"stake":    {txType: core.TxStake, gasLimit: core.GasStake},
	"unstake":  {txType: core.TxUnstake, gasLimit: core.GasUnstake},
}

func prefixedHex(b [32]byte) string {
	return "0x" + crypto.ToHex(b)
}

// CreateKeystoreJSON generates a recoverable ML-DSA-65 wallet and encrypts it with Argon2id + AES-256-GCM.
func CreateKeystoreJSON(password, passphrase string) (*CreateWalletOutput, error) {
	if len(password) < minKeystorePasswordLen {
		return nil, fmt.Errorf("keystore password must be at least %d characters", minKeystorePasswordLen)
	}
	backupPhrase, w, err := crypto.GenerateRecoverableWallet(passphrase)
	if err != nil {
		return nil, err
	}
	defer w.Zeroize()

	encBytes, err := keystore.EncryptToBytes(password, w)
	if err != nil {
		return nil, err
	}
	return &CreateWalletOutput{
		Address:      prefixedHex(w.Address),
		PublicKeyHex: "0x" + hex.EncodeToString(w.PublicKey),
		BackupPhrase: backupPhrase,
		KeystoreJSON: string(encBytes),
	}, nil
}

// RecoverKeystoreJSON restores an ML-DSA-65 wallet from an onx2- backup phrase and seals a new keystore.
func RecoverKeystoreJSON(backupPhrase, passphrase, newPassword string) (*RecoverWalletOutput, error) {
	if strings.TrimSpace(backupPhrase) == "" {
		return nil, errors.New("backup recovery phrase is required")
	}
	if len(newPassword) < minKeystorePasswordLen {
		return nil, fmt.Errorf("keystore password must be at least %d characters", minKeystorePasswordLen)
	}
	w, err := crypto.RecoverWalletFromBackup(backupPhrase, passphrase)
	if err != nil {
		return nil, err
	}
	defer w.Zeroize()

	encBytes, err := keystore.EncryptToBytes(newPassword, w)
	if err != nil {
		return nil, err
	}
	return &RecoverWalletOutput{
		Address:      prefixedHex(w.Address),
		PublicKeyHex: "0x" + hex.EncodeToString(w.PublicKey),
		KeystoreJSON: string(encBytes),
	}, nil
}

// PeekKeystoreAddress parses and validates the stored account address from an encrypted keystore JSON string.
func PeekKeystoreAddress(keystoreJSON string) (string, error) {
	if strings.TrimSpace(keystoreJSON) == "" {
		return "", errors.New("keystore JSON cannot be empty")
	}
	addrHex, err := keystore.PeekAddressFromBytes([]byte(keystoreJSON))
	if err != nil {
		return "", err
	}
	addr, err := crypto.HexToAddress(addrHex)
	if err != nil {
		return "", fmt.Errorf("invalid keystore address: %w", err)
	}
	return prefixedHex(addr), nil
}

// UnlockKeystoreJSON verifies password decryption of an encrypted keystore and returns public metadata only.
func UnlockKeystoreJSON(keystoreJSON, password string) (*UnlockWalletOutput, error) {
	if strings.TrimSpace(keystoreJSON) == "" {
		return nil, errors.New("keystore JSON cannot be empty")
	}
	if password == "" {
		return nil, errors.New("keystore password is required")
	}
	w, err := keystore.DecryptFromBytes([]byte(keystoreJSON), password)
	if err != nil {
		return nil, err
	}
	defer w.Zeroize()

	return &UnlockWalletOutput{
		Address:      prefixedHex(w.Address),
		PublicKeyHex: "0x" + hex.EncodeToString(w.PublicKey),
	}, nil
}

// SignTransactionFromKeystore decrypts a keystore in memory, signs an ONX transaction with ML-DSA-65,
// gob-encodes the wire bytes, and zeroes sensitive key material before returning.
func SignTransactionFromKeystore(reqJSON string) (*SignTxOutput, error) {
	var req SignTxRequest
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		return nil, fmt.Errorf("invalid sign request JSON: %w", err)
	}
	if strings.TrimSpace(req.KeystoreJSON) == "" {
		return nil, errors.New("keystore JSON is required")
	}
	if req.Password == "" {
		return nil, errors.New("keystore password is required")
	}
	if req.ChainID == 0 {
		return nil, errors.New("chainId must be greater than zero")
	}
	if req.GasPrice < core.MinGasPrice {
		return nil, fmt.Errorf("gasPrice must be at least %d nano-ONXC", core.MinGasPrice)
	}

	spec, ok := txSpecMap[strings.ToLower(strings.TrimSpace(req.TxType))]
	if !ok {
		return nil, fmt.Errorf("unsupported txType %q (expected transfer, stake, or unstake)", req.TxType)
	}

	toAddr, err := crypto.HexToAddress(req.To)
	if err != nil {
		return nil, fmt.Errorf("invalid recipient address: %w", err)
	}

	amountNano, err := strconv.ParseUint(strings.TrimSpace(req.AmountNano), 10, 64)
	if err != nil || amountNano == 0 {
		return nil, errors.New("amountNano must be a positive unsigned 64-bit integer string")
	}

	var txData []byte
	if req.Memo != "" && strings.TrimSpace(req.DataHex) != "" {
		return nil, errors.New("specify either memo or dataHex, not both")
	}
	if req.Memo != "" {
		if len(req.Memo) > maxTransferMemoBytes {
			return nil, fmt.Errorf("memo exceeds maximum length of %d bytes", maxTransferMemoBytes)
		}
		txData = []byte(req.Memo)
	} else if strings.TrimSpace(req.DataHex) != "" {
		clean := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(req.DataHex), "0x"), "0X")
		decoded, decErr := hex.DecodeString(clean)
		if decErr != nil {
			return nil, fmt.Errorf("invalid dataHex: %w", decErr)
		}
		if len(decoded) > maxTransferMemoBytes {
			return nil, fmt.Errorf("dataHex exceeds maximum length of %d bytes", maxTransferMemoBytes)
		}
		txData = decoded
	}

	w, err := keystore.DecryptFromBytes([]byte(req.KeystoreJSON), req.Password)
	if err != nil {
		return nil, err
	}
	defer w.Zeroize()

	pubCopy := make([]byte, len(w.PublicKey))
	copy(pubCopy, w.PublicKey)

	tx := &core.Transaction{
		Version:   1,
		ChainID:   req.ChainID,
		Type:      spec.txType,
		Nonce:     req.Nonce,
		From:      w.Address,
		To:        toAddr,
		Amount:    amountNano,
		GasLimit:  spec.gasLimit,
		GasPrice:  req.GasPrice,
		Timestamp: time.Now().UnixNano(),
		Data:      txData,
		PublicKey: pubCopy,
	}

	if err := tx.Sign(w.PrivateKey); err != nil {
		return nil, fmt.Errorf("sign transaction: %w", err)
	}
	if err := tx.ValidateForChain(req.ChainID); err != nil {
		return nil, fmt.Errorf("self-validate signed tx: %w", err)
	}

	encoded, err := tx.MarshalGob()
	if err != nil {
		return nil, fmt.Errorf("gob encode transaction: %w", err)
	}

	return &SignTxOutput{
		TxHash:     prefixedHex(tx.Hash),
		RawTxHex:   "0x" + hex.EncodeToString(encoded),
		From:       prefixedHex(tx.From),
		To:         prefixedHex(tx.To),
		AmountNano: strconv.FormatUint(tx.Amount, 10),
		Nonce:      tx.Nonce,
		GasLimit:   tx.GasLimit,
		GasPrice:   tx.GasPrice,
		ChainID:    tx.ChainID,
	}, nil
}

// WalletBindingDomainPrefix enforces domain separation so binding challenges can never collide with transactions.
const WalletBindingDomainPrefix = "OENEXA:WALLET_BINDING:v1:"

// SignWalletBindingChallengeRequest contains parameters to prove ML-DSA-65 private-key possession.
type SignWalletBindingChallengeRequest struct {
	KeystoreJSON     string `json:"keystoreJson"`
	Password         string `json:"password"`
	ChallengeMessage string `json:"challengeMessage"`
}

// SignWalletBindingChallengeOutput contains the ML-DSA-65 proof-of-possession signature and canonical address.
type SignWalletBindingChallengeOutput struct {
	Address        string `json:"address"`
	PublicKeyHex   string `json:"publicKeyHex"`
	SignatureHex   string `json:"signatureHex"`
	Algorithm      string `json:"algorithm"`
	BindingVersion string `json:"bindingVersion"`
}

// SignWalletBindingChallenge decrypts the keystore and signs a domain-separated wallet binding challenge using ML-DSA-65.
func SignWalletBindingChallenge(reqJSON string) (*SignWalletBindingChallengeOutput, error) {
	var req SignWalletBindingChallengeRequest
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		return nil, fmt.Errorf("invalid binding challenge request JSON: %w", err)
	}
	if strings.TrimSpace(req.KeystoreJSON) == "" {
		return nil, errors.New("keystoreJson is required")
	}
	if req.Password == "" {
		return nil, errors.New("keystore password is required")
	}
	msg := strings.TrimSpace(req.ChallengeMessage)
	if !strings.HasPrefix(msg, WalletBindingDomainPrefix) || len(msg) <= len(WalletBindingDomainPrefix) {
		return nil, fmt.Errorf("challengeMessage must start with domain prefix %q", WalletBindingDomainPrefix)
	}

	w, err := keystore.DecryptFromBytes([]byte(req.KeystoreJSON), req.Password)
	if err != nil {
		return nil, err
	}
	defer w.Zeroize()

	sig, err := crypto.Sign(w.PrivateKey, []byte(msg))
	if err != nil {
		return nil, fmt.Errorf("sign wallet binding challenge: %w", err)
	}
	ok, err := crypto.Verify(w.PublicKey, []byte(msg), sig)
	if err != nil || !ok {
		return nil, errors.New("self-verification of ML-DSA-65 wallet binding signature failed")
	}

	return &SignWalletBindingChallengeOutput{
		Address:        prefixedHex(w.Address),
		PublicKeyHex:   "0x" + hex.EncodeToString(w.PublicKey),
		SignatureHex:   "0x" + hex.EncodeToString(sig),
		Algorithm:      "ML-DSA-65",
		BindingVersion: "v1",
	}, nil
}
