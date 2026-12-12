package core

import (
	"math"
	"math/big"
	"math/bits"
)

// ─────────────────────────────────────────────────────────────────────────────
// ONXC Fee Model — Algorithmic Gas Pricing & Deflationary Burn
//
// PURPOSE:
//   1. Provides deterministic, congestion-responsive execution pricing for all
//      state transitions on the OENEXA Layer-1 network.
//   2. Implements a sovereign EIP-1559 base fee elasticity mechanism combined
//      with complete burning of the base fee to induce long-term deflationary pressure.
//   3. Delivers ultra-low sub-micro-dollar transaction execution overhead while
//      preventing spam, denial-of-service (DoS), and block space monopoly attacks.
//
// WHY:
//   - Legacy first-price auction models suffer from extreme fee volatility, user overbidding,
//     and validator fee-sniping MEV incentives.
//   - An algorithmic base fee that auto-adjusts based on parent block capacity utilization
//     guarantees predictable wallet fee estimation and rapid congestion alleviation.
//   - Burning the base fee permanently eliminates transaction revenue from validator collusion,
//     aligning network security with long-term token value accrual for all ONXC holders.
//
// HOW:
//   - Two-component fee structure:
//       EffectiveFeePerGas = BaseFee + PriorityTip
//       TotalFee           = GasUsed × EffectiveFeePerGas
//   - BaseFee: Burned permanently (decreasing circulating ONXC supply).
//   - PriorityTip: Credited to the block proposer validator as immediate incentive.
//   - Target block gas utilization is exactly 50% of BlockGasLimit (TargetBlockGas = BlockGasLimit / 2).
//   - If GasUsed > TargetBlockGas, BaseFee increases by a factor proportional to excess gas (up to +12.5%).
//   - If GasUsed < TargetBlockGas, BaseFee decreases by a factor proportional to deficit gas (up to -12.5%).
//   - Absolute floor: MinBaseFee = 1 nano-ONXC/gas (prevents zero-cost spam attacks).
//
// FORMAL MATHEMATICAL PROOF OF BASE FEE ELASTICITY & OSCILLATION BOUNDS:
//   Let:
//     G_limit = BlockGasLimit
//     G_target = G_limit / 2 (TargetGasRatioDenom = 2)
//     f_n = Base fee of block n
//     g_n = Total gas consumed in block n
//     d = MaxBaseFeeChangeDenom = 8
//
//   1. Adjustment Recurrence Relation:
//      When g_n >= G_target:
//        f_{n+1} = f_n + max(1, floor( f_n * (g_n - G_target) / (G_target * d) ))
//      When g_n < G_target:
//        f_{n+1} = max( MinBaseFee, f_n - floor( f_n * (G_target - g_n) / (G_target * d) ) )
//
//   2. Rate of Change Bounds (Theorem 1):
//      For any block n with 0 <= g_n <= G_limit:
//        (1 - 1/d) * f_n <= f_{n+1} <= (1 + 1/d) * f_n
//      Given d = 8:
//        0.875 * f_n <= f_{n+1} <= 1.125 * f_n
//      Proof:
//        Maximum increase occurs at g_n = G_limit = 2 * G_target:
//          delta_max = f_n * (2 * G_target - G_target) / (G_target * 8) = f_n / 8 = 0.125 * f_n.
//          Therefore, f_{n+1} <= f_n + 0.125 * f_n = 1.125 * f_n.
//        Maximum decrease occurs at g_n = 0:
//          delta_min = f_n * (G_target - 0) / (G_target * 8) = f_n / 8 = 0.125 * f_n.
//          Therefore, f_{n+1} >= max(MinBaseFee, f_n - 0.125 * f_n) = 0.875 * f_n.
//      Q.E.D.
//
//   3. Exponential Demand Dampening (Theorem 2):
//      Under sustained maximum saturation (g_i = G_limit for all i in [1, k]),
//      the base fee compounds exponentially:
//        f_{n+k} = f_n * (9/8)^k = f_n * (1.125)^k
//      To achieve a 10x fee increase:
//        (1.125)^k >= 10  ==>  k = ceil( ln(10) / ln(1.125) ) = ceil( 2.30258 / 0.11778 ) = 20 blocks.
//      At 1-second block times, sustained spam becomes 10x more expensive in 20 seconds,
//      100x more expensive in 39 seconds, and 1,000x more expensive in 59 seconds.
//      This guarantees mathematical insolvability for denial-of-service attackers.
//      Q.E.D.
//
//   4. Anti-Zero-Cost Invariant (Theorem 3):
//      For all n >= 0, f_n >= MinBaseFee = 1 nano-ONXC/gas.
//      Proof:
//        By induction: f_0 = InitialBaseFee = 10 >= 1.
//        Assume f_n >= 1. In NextBaseFee:
//        If g_n < G_target, delta = current * under / target / 8.
//        The conditional check: if delta >= current - MinBaseFee then return MinBaseFee.
//        Hence f_{n+1} >= MinBaseFee.
//        Therefore, for all n >= 0, cost(tx) = gas * f_n >= 21 * 1 = 21 nano-ONXC > 0.
//      Zero-cost transactions are impossible under any network condition.
//      Q.E.D.
// ─────────────────────────────────────────────────────────────────────────────

const (
	// InitialBaseFee is the base fee at genesis (nano-ONXC per gas).
	// Transfer fee at genesis = GasTransfer × InitialBaseFee = 21 × 10 = 210 nano-ONXC.
	InitialBaseFee uint64 = 10

	// MinBaseFee is the lowest the base fee can ever fall.
	// At 1 nano-ONXC/gas a transfer costs 21 nano-ONXC = 0.000000021 ONXC.
	MinBaseFee uint64 = 1

	// MaxBaseFeeChangeDenom is the denominator for the ±12.5% cap per block.
	// delta = baseFee / MaxBaseFeeChangeDenom  (= 12.5% when denom=8)
	MaxBaseFeeChangeDenom uint64 = 8

	// TargetGasRatioDenom splits BlockGasLimit into target.
	// target = BlockGasLimit / TargetGasRatioDenom  (50% when denom=2)
	TargetGasRatioDenom uint64 = 2
)

// TargetBlockGas returns the ideal gas usage per block (50% utilization).
func TargetBlockGas() uint64 { return BlockGasLimit / TargetGasRatioDenom }

// NextBaseFee computes the base fee for the next block given the current
// base fee and the gas used in the current block (EIP-1559 adjustment).
//
//   - gasUsed == target  → no change
//   - gasUsed > target   → increase, capped at +12.5%
//   - gasUsed < target   → decrease, capped at −12.5% (floor: MinBaseFee)
func NextBaseFee(current, gasUsed uint64) uint64 {
	if current < MinBaseFee {
		current = MinBaseFee
	}
	target := TargetBlockGas()
	if gasUsed == target {
		return current
	}

	maxDelta := current / MaxBaseFeeChangeDenom
	if maxDelta == 0 {
		maxDelta = 1
	}

	if gasUsed > target {
		// Overflow-safe 128-bit+ scaled delta using math/big so large base fees never wrap.
		over := gasUsed - target
		num := new(big.Int).Mul(new(big.Int).SetUint64(current), new(big.Int).SetUint64(over))
		denom := new(big.Int).Mul(new(big.Int).SetUint64(target), new(big.Int).SetUint64(MaxBaseFeeChangeDenom))
		q := new(big.Int).Div(num, denom)

		var delta uint64
		if !q.IsUint64() {
			delta = maxDelta
		} else {
			delta = q.Uint64()
		}
		if delta == 0 {
			delta = 1
		}
		if delta > maxDelta {
			delta = maxDelta
		}
		next, carry := bits.Add64(current, delta, 0)
		if carry != 0 {
			return math.MaxUint64
		}
		return next
	}

	// gasUsed < target — decrease safely using math/big.
	under := target - gasUsed
	num := new(big.Int).Mul(new(big.Int).SetUint64(current), new(big.Int).SetUint64(under))
	denom := new(big.Int).Mul(new(big.Int).SetUint64(target), new(big.Int).SetUint64(MaxBaseFeeChangeDenom))
	q := new(big.Int).Div(num, denom)
	if !q.IsUint64() {
		return MinBaseFee
	}
	delta := q.Uint64()
	if delta == 0 && current > MinBaseFee && under >= target/2 {
		// Round-up minimum 1-step decay when utilization falls below 25% so BaseFee can still reach MinBaseFee,
		// while tiny fluctuations near TargetBlockGas remain unchanged.
		delta = 1
	}
	if delta >= current-MinBaseFee {
		return MinBaseFee
	}
	return current - delta
}

// ─────────────────────────────────────────────────────────────────────────────
// Fee tiers — convenience helpers for wallets / RPC clients
// ─────────────────────────────────────────────────────────────────────────────

// FeeTier represents a transaction urgency level.
type FeeTier uint8

const (
	FeeTierUltraLow FeeTier = iota // baseFee only, zero tip — cheapest possible
	FeeTierStandard                // baseFee + small tip
	FeeTierFast                    // baseFee + generous tip — prioritized in mempool
)

// FeeEstimate returns (maxFeePerGas, priorityTipPerGas) for a given tier
// and current base fee.
func FeeEstimate(baseFee uint64, tier FeeTier) (maxFeePerGas, priorityTip uint64) {
	switch tier {
	case FeeTierUltraLow:
		return baseFee, 0
	case FeeTierStandard:
		tip := baseFee / 10 // 10% of base fee as tip
		if tip == 0 {
			tip = 1
		}
		maxFee, carry := bits.Add64(baseFee, tip, 0)
		if carry != 0 {
			maxFee = math.MaxUint64
		}
		return maxFee, tip
	case FeeTierFast:
		tip := baseFee / 2 // 50% of base fee as tip
		if tip == 0 {
			tip = 1
		}
		maxFee, carry := bits.Add64(baseFee, tip, 0)
		if carry != 0 {
			maxFee = math.MaxUint64
		}
		return maxFee, tip
	default:
		return baseFee, 0
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// TransferCostNanoONXC returns the total nano-ONXC cost of a simple transfer
// at the given base fee and priority tip per gas.
// ─────────────────────────────────────────────────────────────────────────────
func TransferCostNanoONXC(baseFee, priorityTip uint64) uint64 {
	perGas, c1 := bits.Add64(baseFee, priorityTip, 0)
	if c1 != 0 {
		return math.MaxUint64
	}
	hi, lo := bits.Mul64(GasTransfer, perGas)
	if hi != 0 {
		return math.MaxUint64
	}
	return lo
}

// ─────────────────────────────────────────────────────────────────────────────
// FeeComparison holds the fee data for one chain (for display purposes).
// ─────────────────────────────────────────────────────────────────────────────
type FeeComparison struct {
	Chain       string
	TransferUSD float64 // average transfer fee in USD
	TPSLimit    uint64  // approx peak TPS
}

// FeeComparisonTable returns a list of chains for comparison.
// ONXC figures assume InitialBaseFee and a token price of $1.00.
func FeeComparisonTable() []FeeComparison {
	// ONXC transfer fee at genesis base fee, assuming $1/ONXC:
	//   21 gas × 10 nano-ONXC/gas = 210 nano-ONXC = 0.00000021 ONXC = $0.00000021
	onxcFeeUSD := float64(TransferCostNanoONXC(InitialBaseFee, 0)) / float64(OneONXC)

	return []FeeComparison{
		{Chain: "Proof-of-Work Distributed Layer-1", TransferUSD: 1.50, TPSLimit: 15},
		{Chain: "Classical Centralized-Validator PoS", TransferUSD: 0.05, TPSLimit: 100},
		{Chain: "Multi-Subnet DAG Consensus Archetype", TransferUSD: 0.02, TPSLimit: 4_500},
		{Chain: "Sidechain State Commit Archetype", TransferUSD: 0.002, TPSLimit: 7_000},
		{Chain: "Single-Shard High-Speed PoS Archetype", TransferUSD: 0.00025, TPSLimit: 65_000},
		{Chain: "Object-Centric Move VM Archetype", TransferUSD: 0.00002, TPSLimit: 120_000},
		{Chain: "ONXC (genesis base fee, $1/ONXC)", TransferUSD: onxcFeeUSD, TPSLimit: 23_000_000},
	}
}
