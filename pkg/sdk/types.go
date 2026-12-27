// Package sdk provides a stable, public Go client and offline ML-DSA-65 signing SDK
// for ONX Chain (ONXC Layer-1 Post-Quantum Blockchain).
package sdk

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"
	"strconv"
	"strings"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

const (
	SDKVersion = "0.1.0"

	CurrencySymbol = "ONXC"
	Decimals       = 9
	OneONXC        = core.OneONXC
	MaxSupplyNano  = core.MaxSupply

	MainnetChainID uint64 = 1
	TestnetChainID uint64 = 2

	AddressSize    = crypto.AddressSize
	HashSize       = crypto.HashSize
	PublicKeySize  = crypto.PublicKeySize
	PrivateKeySize = crypto.PrivateKeySize
	SignatureSize  = crypto.SignatureSize

	TxTypeTransfer uint8 = uint8(core.TxTransfer)
	TxTypeDeploy   uint8 = uint8(core.TxDeploy)
	TxTypeCall     uint8 = uint8(core.TxCall)
	TxTypeStake    uint8 = uint8(core.TxStake)
	TxTypeUnstake  uint8 = uint8(core.TxUnstake)

	DefaultGasTransfer = core.GasTransfer
	MinGasPrice        = core.MinGasPrice
)

var (
	ErrNotFound        = errors.New("sdk: resource not found")
	ErrInvalidAddress  = errors.New("sdk: invalid ONX Chain address")
	ErrInvalidHash     = errors.New("sdk: invalid 32-byte hash")
	ErrInvalidAmount   = errors.New("sdk: invalid ONXC amount")
	ErrFinalityTimeout = errors.New("sdk: transaction finality wait timed out")
)

// NetworkConfig defines canonical connection coordinates for an ONX Chain network.
type NetworkConfig struct {
	Name           string
	ChainID        uint64
	RPCEndpoint    string
	ExplorerURL    string
	CurrencySymbol string
	Decimals       int
}

// MainnetNetwork returns canonical ONX Chain mainnet metadata.
func MainnetNetwork() NetworkConfig {
	return NetworkConfig{
		Name:           "mainnet",
		ChainID:        MainnetChainID,
		RPCEndpoint:    "https://rpc.oenexa.com",
		ExplorerURL:    "https://explorer.oenexa.com",
		CurrencySymbol: CurrencySymbol,
		Decimals:       Decimals,
	}
}

// TestnetNetwork returns canonical ONX Chain testnet metadata.
func TestnetNetwork() NetworkConfig {
	return NetworkConfig{
		Name:           "testnet",
		ChainID:        TestnetChainID,
		RPCEndpoint:    "http://127.0.0.1:8545",
		ExplorerURL:    "http://127.0.0.1:5173",
		CurrencySymbol: CurrencySymbol,
		Decimals:       Decimals,
	}
}

// Address represents a 32-byte ONX Chain SHA-3-256 sovereign address.
type Address [AddressSize]byte

// Hash represents a 32-byte ONX Chain SHA-3-256 digest.
type Hash [HashSize]byte

// ParseAddress parses a 64-hex-character (optionally 0x-prefixed) ONX Chain address.
func ParseAddress(raw string) (Address, error) {
	a, err := crypto.HexToAddress(strings.TrimSpace(raw))
	if err != nil {
		return Address{}, fmt.Errorf("%w: %w", ErrInvalidAddress, err)
	}
	return Address(a), nil
}

// ValidateAddress returns nil iff raw is a valid 32-byte hex ONX Chain address.
func ValidateAddress(raw string) error {
	_, err := ParseAddress(raw)
	return err
}

// Hex returns the lowercase 0x-prefixed hex representation of a.
func (a Address) Hex() string { return "0x" + hex.EncodeToString(a[:]) }

// String implements fmt.Stringer.
func (a Address) String() string { return a.Hex() }

// ParseHash parses a 64-hex-character (optionally 0x-prefixed) SHA-3-256 hash.
func ParseHash(raw string) (Hash, error) {
	clean := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "0x"), "0X")
	h, err := crypto.HexToHash(clean)
	if err != nil {
		return Hash{}, fmt.Errorf("%w: %w", ErrInvalidHash, err)
	}
	return Hash(h), nil
}

// Hex returns the lowercase 0x-prefixed hex representation of h.
func (h Hash) Hex() string { return "0x" + hex.EncodeToString(h[:]) }

// String implements fmt.Stringer.
func (h Hash) String() string { return h.Hex() }

// ParseONXC parses a non-negative decimal ONXC string (up to 9 fractional digits)
// into exact atomic nano-ONXC base units using pure integer arithmetic.
func ParseONXC(decimalStr string) (uint64, error) {
	s := strings.TrimSpace(decimalStr)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, fmt.Errorf("%w: %q", ErrInvalidAmount, decimalStr)
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("%w: multiple decimal points in %q", ErrInvalidAmount, decimalStr)
	}
	wholeStr := parts[0]
	if wholeStr == "" {
		return 0, fmt.Errorf("%w: missing integer part in %q", ErrInvalidAmount, decimalStr)
	}
	whole, err := strconv.ParseUint(wholeStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalidAmount, err)
	}
	var frac uint64
	if len(parts) == 2 {
		fracStr := parts[1]
		if len(fracStr) == 0 || len(fracStr) > Decimals {
			return 0, fmt.Errorf("%w: fractional part must have 1..%d digits", ErrInvalidAmount, Decimals)
		}
		for i := 0; i < len(fracStr); i++ {
			if fracStr[i] < '0' || fracStr[i] > '9' {
				return 0, fmt.Errorf("%w: invalid digit in %q", ErrInvalidAmount, decimalStr)
			}
		}
		padded := fracStr + strings.Repeat("0", Decimals-len(fracStr))
		frac, err = strconv.ParseUint(padded, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%w: %w", ErrInvalidAmount, err)
		}
	}
	hi, wholeNano := bits.Mul64(whole, OneONXC)
	if hi != 0 {
		return 0, fmt.Errorf("%w: overflow", ErrInvalidAmount)
	}
	sum, carry := bits.Add64(wholeNano, frac, 0)
	if carry != 0 {
		return 0, fmt.Errorf("%w: overflow", ErrInvalidAmount)
	}
	return sum, nil
}

// FormatONXC formats atomic nano-ONXC base units into an exact canonical decimal ONXC string.
func FormatONXC(nano uint64) string {
	whole := nano / OneONXC
	rem := nano % OneONXC
	if rem == 0 {
		return strconv.FormatUint(whole, 10)
	}
	frac := fmt.Sprintf("%09d", rem)
	frac = strings.TrimRight(frac, "0")
	return fmt.Sprintf("%d.%s", whole, frac)
}

// RPCError represents a structured JSON-RPC 2.0 or HTTP transport error.
type RPCError struct {
	Code       int    `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"-"`
}

func (e *RPCError) Error() string {
	if e.HTTPStatus != 0 && e.Code == 0 {
		return fmt.Sprintf("rpc http %d: %s", e.HTTPStatus, e.Message)
	}
	return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
}

// ChainInfo summarizes live node tip, consensus, fee market, and P2P telemetry.
type ChainInfo struct {
	ChainID       uint64 `json:"chain_id"`
	Height        uint64 `json:"height"`
	TipHash       string `json:"tip_hash"`
	Validators    int    `json:"validators"`
	ValidatorAddr string `json:"validator_addr"`
	Round         uint32 `json:"round"`
	MempoolLen    int    `json:"mempool_len"`
	BaseFee       uint64 `json:"base_fee"`
	GasLimit      uint64 `json:"gas_limit"`
	PeerCount     int    `json:"peer_count"`
}

// BalanceDetail represents an account's exact nano-ONXC balance.
type BalanceDetail struct {
	Address     string `json:"address"`
	BalanceNano uint64 `json:"balance_nano_onxc"`
	BalanceStr  string `json:"balance_nano_str"`
	BalanceONXC float64 `json:"balance_onxc"`
}

// FeeEstimate summarizes EIP-1559 fee recommendations in nano-ONXC per gas.
type FeeEstimate struct {
	BaseFee                  uint64 `json:"base_fee"`
	UltraLowTip              uint64 `json:"ultra_low_tip"`
	StandardTip              uint64 `json:"standard_tip"`
	FastTip                  uint64 `json:"fast_tip"`
	TransferStandardNanoONXC uint64 `json:"transfer_standard_nano_onxc"`
}

// Block represents a finalized ONX Chain block.
type Block struct {
	Height        uint64            `json:"height"`
	Hash          string            `json:"hash"`
	PrevHash      string            `json:"prev_hash"`
	StateRoot     string            `json:"state_root"`
	MerkleRoot    string            `json:"merkle_root"`
	Timestamp     int64             `json:"timestamp"`
	ValidatorAddr string            `json:"validator_addr"`
	GasUsed       uint64            `json:"gas_used"`
	GasLimit      uint64            `json:"gas_limit"`
	BaseFee       uint64            `json:"base_fee"`
	BurnedFees    uint64            `json:"burned_fees"`
	TxCount       int               `json:"tx_count"`
	Transactions  []TransactionInfo `json:"transactions"`
}

// TransactionInfo represents a transaction returned by JSON-RPC queries.
type TransactionInfo struct {
	Hash      string `json:"hash"`
	Type      uint8  `json:"type"`
	From      string `json:"from"`
	To        string `json:"to"`
	Amount    uint64 `json:"amount"`
	Nonce     uint64 `json:"nonce"`
	GasLimit  uint64 `json:"gas_limit"`
	GasPrice  uint64 `json:"gas_price"`
	Timestamp int64  `json:"timestamp"`
}

// Receipt represents a finalized transaction execution receipt.
type Receipt struct {
	TransactionHash   string `json:"transactionHash"`
	TransactionIndex  string `json:"transactionIndex"`
	BlockHash         string `json:"blockHash"`
	BlockNumber       string `json:"blockNumber"`
	From              string `json:"from"`
	To                string `json:"to"`
	GasUsed           string `json:"gasUsed"`
	EffectiveGasPrice string `json:"effectiveGasPrice"`
	Status            string `json:"status"`
	Error             string `json:"error,omitempty"`
}

// AddressTxEntry describes a finalized historical transaction for an address.
type AddressTxEntry struct {
	Hash        string `json:"hash"`
	BlockHeight uint64 `json:"block_height"`
	BlockHash   string `json:"block_hash"`
	TxIndex     uint32 `json:"tx_index"`
	Timestamp   int64  `json:"timestamp"`
	Type        uint8  `json:"type"`
	Direction   string `json:"direction"`
	From        string `json:"from"`
	To          string `json:"to"`
	AmountNano  string `json:"amount_nano"`
	GasUsed     uint64 `json:"gas_used"`
	FeeNano     string `json:"fee_nano"`
	Success     bool   `json:"success"`
}

// AddressTransactionsPage is the paginated response of onxc_getAddressTransactions.
type AddressTransactionsPage struct {
	Address      string           `json:"address"`
	Total        int              `json:"total"`
	Offset       int              `json:"offset"`
	Limit        int              `json:"limit"`
	Transactions []AddressTxEntry `json:"transactions"`
}

// SupplyInfo summarizes deterministic ONXC supply accounting at the committed tip.
type SupplyInfo struct {
	Height                   uint64 `json:"height"`
	GrossCirculatingNano     uint64 `json:"gross_circulating_supply_nano"`
	BurnedFeesNano           uint64 `json:"burned_fees_nano"`
	BurnedFeesNanoStr        string `json:"burned_fees_nano_str"`
	CirculatingSupplyNano    uint64 `json:"circulating_supply_nano"`
	CirculatingSupplyNanoStr string `json:"circulating_supply_nano_str"`
	MaxSupplyNanoStr         string `json:"max_supply_nano_str"`
	Ticker                   string `json:"ticker"`
}

// FinalityStatus reports whether a transaction has achieved instant BFT finality.
type FinalityStatus struct {
	TxHash        Hash
	Finalized     bool
	Success       bool
	BlockHeight   uint64
	BlockHash     string
	Confirmations uint64
	Receipt       *Receipt
}
