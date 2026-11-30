package core

// TxType enumerates supported transaction types.
type TxType uint8

const (
	TxTransfer         TxType = 0x01
	TxDeploy           TxType = 0x02
	TxCall             TxType = 0x03
	TxStake            TxType = 0x04
	TxUnstake          TxType = 0x05
	TxShield           TxType = 0x06 // Transparent -> Shielded Pool
	TxUnshield         TxType = 0x07 // Shielded Pool -> Transparent
	TxShieldedTransfer TxType = 0x08 // Shielded -> Shielded Pool
)

// IsValidTxType reports whether t is a recognized protocol transaction type.
func IsValidTxType(t TxType) bool {
	return t >= TxTransfer && t <= TxShieldedTransfer
}

// Currency units — 9 decimal places (1 ONXC = 1_000_000_000 nano-ONXC).
// ONXC stands for "Open Network for the Next Generation Coin".
const (
	NanoONXC  uint64 = 1
	OneONXC   uint64 = 1_000_000_000         // 10^9 nano-ONXC
	MaxSupply uint64 = 100_000_000 * OneONXC // 100M ONXC = 10^17 nano-ONXC (fits uint64)
)

// ─────────────────────────────────────────────────────────────────────────────
// Gas & size constants — ultra-low to make ONXC a low-fee Layer-1 chain.
// ─────────────────────────────────────────────────────────────────────────────
const (
	GasTransfer         uint64 = 21          // standard transfer
	GasDeploy           uint64 = 5_000       // WASM contract deployment
	GasCall             uint64 = 500         // WASM contract call
	GasStake            uint64 = 100         // validator delegation stake
	GasUnstake          uint64 = 100         // validator delegation unstake
	GasShield           uint64 = 50          // transparent to shielded deposit
	GasUnshield         uint64 = 100         // shielded to transparent withdraw
	GasShieldedTransfer uint64 = 150         // shielded-to-shielded transfer
	BlockGasLimit       uint64 = 500_000_000 // high block gas limit
	MinGasPrice         uint64 = 1           // 1 nano-ONXC/gas absolute floor
	MaxTxDataSize       int    = 1024 * 1024 // 1 MiB max transaction payload
)

// Chain metadata.
const (
	CoinName        = "Open Network for the Next Generation Coin"
	Ticker          = "ONXC"
	Decimals        = 9
	ProtocolVersion = 1
	ChainID         = 1
)

// BlockIntervalSec is the target block time in seconds.
const BlockIntervalSec = 2
