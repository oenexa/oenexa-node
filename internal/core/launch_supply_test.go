package core_test

import (
	"github.com/oenexa/oenexa/internal/core"
	"testing"
)

func TestLaunchSupplyBoundaries(t *testing.T) {
	t.Run("Given the published integer schedule, When crossing every halving, Then the exact gross issuance stays below the cap", func(t *testing.T) {
		// Given
		const interval = 1_000_000
		var reward uint64 = 45_000_000_000
		var minted uint64
		// When
		for era := uint64(0); era < 32; era++ {
			first := era*interval + 1
			last := first + interval - 1
			minted += reward * interval
			// Then
			if core.BlockReward(first) != reward || core.BlockReward(last) != reward || core.TotalEmissionAt(last) != minted {
				t.Fatalf("era %d differs from launch schedule", era)
			}
			reward /= 2
		}
		if core.BlockReward(0) != 0 || core.BlockReward(32*interval+1) != 0 || minted+core.GenesisPremine != 99_999_999_969_000_000 || minted+core.GenesisPremine >= core.MaxSupply {
			t.Fatal("genesis, terminal reward or gross supply mismatch")
		}
	})
}
