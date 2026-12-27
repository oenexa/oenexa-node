package core

import (
	"bytes"
	"encoding/gob"
	"math/rand"
	"testing"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestTokenomics_PremineAndScheduleInvariants(t *testing.T) {
	if err := VerifyPremineSplit(); err != nil {
		t.Fatalf("VerifyPremineSplit failed: %v", err)
	}
	if TreasuryAllocation+LiquidityReserve+StakingBootstrap != GenesisPremine {
		t.Fatalf("premine split mismatch: got %d, want %d",
			TreasuryAllocation+LiquidityReserve+StakingBootstrap, GenesisPremine)
	}
	if LiquidityReserve != 3_000_000*OneONXC {
		t.Fatalf("LiquidityReserve = %d, want 3,000,000 ONXC", LiquidityReserve)
	}
	if MaxSupply != 100_000_000*OneONXC {
		t.Fatalf("MaxSupply = %d, want 100,000,000 ONXC", MaxSupply)
	}

	sched := GenerateSupplySchedule()
	if len(sched) != int(HalvingEras+1) {
		t.Fatalf("schedule len = %d, want %d", len(sched), HalvingEras+1)
	}
	if sched[0].BlockRewardNano != 45*OneONXC {
		t.Fatalf("era 0 reward = %d, want 45 ONXC", sched[0].BlockRewardNano)
	}
	if sched[HalvingEras].BlockRewardNano != 0 {
		t.Fatalf("terminal era %d reward = %d, want 0", HalvingEras, sched[HalvingEras].BlockRewardNano)
	}
	var sumEmission uint64
	for i, era := range sched {
		sumEmission += era.EraEmissionNano
		if era.CumulativeIssuedNano != GenesisPremine+sumEmission {
			t.Fatalf("era %d cumulative mismatch: got %d, want %d", i, era.CumulativeIssuedNano, GenesisPremine+sumEmission)
		}
		if err := CheckSupplyCap(era.CumulativeIssuedNano); err != nil {
			t.Fatalf("era %d violated hard cap: %v", i, err)
		}
		if i > 0 && era.BlockRewardNano > sched[i-1].BlockRewardNano {
			t.Fatalf("era %d reward increased (%d > %d)", i, era.BlockRewardNano, sched[i-1].BlockRewardNano)
		}
	}
	if sumEmission != MaxEmissionNanoONXC {
		t.Fatalf("exact integer emission = %d, want MaxEmissionNanoONXC=%d", sumEmission, MaxEmissionNanoONXC)
	}
	if GenesisPremine+sumEmission != MaxGrossSupplyNanoONXC {
		t.Fatalf("gross max supply = %d, want %d", GenesisPremine+sumEmission, MaxGrossSupplyNanoONXC)
	}
	if MaxGrossSupplyNanoONXC > MaxSupply {
		t.Fatalf("MaxGrossSupplyNanoONXC %d exceeds MaxSupply %d", MaxGrossSupplyNanoONXC, MaxSupply)
	}
	if err := CheckSupplyCap(MaxSupply + 1); err == nil {
		t.Fatal("expected CheckSupplyCap(MaxSupply+1) to fail")
	}
}

func TestTokenomics_PropertyBasedMonetaryInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(20261227)) // deterministic seed
	heights := []uint64{
		0, 1, 2, HalvingInterval - 1, HalvingInterval, HalvingInterval + 1,
		2*HalvingInterval - 1, 2 * HalvingInterval, 2*HalvingInterval + 1,
		31 * HalvingInterval, 32 * HalvingInterval, 32*HalvingInterval + 1,
		50 * HalvingInterval,
	}
	for i := 0; i < 250; i++ {
		heights = append(heights, uint64(rng.Int63n(int64(40*HalvingInterval))))
	}

	for _, h := range heights {
		circ := CirculatingSupply(h)
		if circ < GenesisPremine {
			t.Fatalf("height %d: CirculatingSupply %d < GenesisPremine %d", h, circ, GenesisPremine)
		}
		if circ > MaxSupply {
			t.Fatalf("height %d: CirculatingSupply %d > MaxSupply %d", h, circ, MaxSupply)
		}
		if h > 0 {
			prev := CirculatingSupply(h - 1)
			delta := circ - prev
			want := BlockReward(h)
			if delta != want {
				t.Fatalf("height %d: CirculatingSupply delta %d != BlockReward(%d)=%d", h, delta, h, want)
			}
		}
		// NetCirculatingSupply with burn must never underflow or exceed gross supply.
		if net := NetCirculatingSupply(h, circ+500); net != 0 {
			t.Fatalf("height %d: expected clamped net supply 0, got %d", h, net)
		}
		if net := NetCirculatingSupply(h, 12345); net > circ {
			t.Fatalf("height %d: net supply %d > gross %d", h, net, circ)
		}
	}
}

func TestNewMainnetGenesisConfig_PreventsDoubleAllocation(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}
	vals := []GenesisValidator{{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 100}}

	var treasury, liquidity, staking [crypto.AddressSize]byte
	treasury[0] = 0x01
	liquidity[0] = 0x02
	staking[0] = 0x03

	cfg, err := NewMainnetGenesisConfig(treasury, liquidity, staking, vals)
	if err != nil {
		t.Fatalf("NewMainnetGenesisConfig valid failed: %v", err)
	}
	total, err := cfg.TotalAllocation()
	if err != nil || total != GenesisPremine {
		t.Fatalf("TotalAllocation = %d (err=%v), want GenesisPremine=%d", total, err, GenesisPremine)
	}
	if cfg.Allocations[liquidity] != LiquidityReserve {
		t.Fatalf("liquidity allocation = %d, want %d", cfg.Allocations[liquidity], LiquidityReserve)
	}

	// Duplicate reserve address must be rejected.
	if _, err := NewMainnetGenesisConfig(treasury, treasury, staking, vals); err == nil {
		t.Fatal("expected error for duplicate treasury/liquidity reserve address")
	}
	// Zero address must be rejected.
	if _, err := NewMainnetGenesisConfig([crypto.AddressSize]byte{}, liquidity, staking, vals); err == nil {
		t.Fatal("expected error for zero treasury address")
	}
}

func TestTransactionCanonicalBinaryCodec_RoundTripAndCompatibility(t *testing.T) {
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("NewWallet: %v", err)
	}
	from, pub, priv := w.Address, w.PublicKey, w.PrivateKey
	var to [crypto.AddressSize]byte
	to[0] = 0xAB
	to[31] = 0xCD

	tx := NewTransfer(from, to, pub, 7, 123_456_789, 50)
	tx.ChainID = ChainID
	tx.Data = []byte{0xde, 0xad, 0xbe, 0xef}
	if err := tx.Sign(priv); err != nil {
		t.Fatalf("Sign: %v", err)
	}

	bin, err := tx.EncodeCanonicalBinary()
	if err != nil {
		t.Fatalf("EncodeCanonicalBinary: %v", err)
	}
	if !bytes.HasPrefix(bin, TxBinaryMagicV1) {
		t.Fatal("missing ONXTX01 wire magic")
	}

	decoded, err := DecodeRawTransaction(bin)
	if err != nil {
		t.Fatalf("DecodeRawTransaction(ONXTX01): %v", err)
	}
	if decoded.Hash != tx.Hash || decoded.Nonce != tx.Nonce || decoded.Amount != tx.Amount ||
		decoded.ChainID != tx.ChainID || !bytes.Equal(decoded.Data, tx.Data) {
		t.Fatal("decoded ONXTX01 transaction fields mismatch")
	}
	if err := decoded.ValidateForChain(ChainID); err != nil {
		t.Fatalf("decoded ONXTX01 ValidateForChain failed: %v", err)
	}

	// Trailing garbage must be rejected.
	if _, err := UnmarshalTransactionBinary(append(append([]byte(nil), bin...), 0xFF)); err == nil {
		t.Fatal("expected trailing byte rejection")
	}

	// Legacy gob decoding must remain supported by DecodeRawTransaction.
	var gobBuf bytes.Buffer
	if err := gob.NewEncoder(&gobBuf).Encode(tx); err != nil {
		t.Fatalf("gob encode: %v", err)
	}
	gobDecoded, err := DecodeRawTransaction(gobBuf.Bytes())
	if err != nil {
		t.Fatalf("DecodeRawTransaction(gob): %v", err)
	}
	if gobDecoded.Hash != tx.Hash {
		t.Fatal("decoded legacy gob tx hash mismatch")
	}
}
