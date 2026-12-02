package test_test

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

func TestLoad_BurstSignedTxsAndEIP1559Fees(t *testing.T) {
	valWallet, err := crypto.NewWallet()
	if err != nil {
		t.Fatalf("validator wallet: %v", err)
	}
	vs, err := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: valWallet.Address, PublicKey: valWallet.PublicKey, VotingPower: 1},
	})
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}

	const numSenders = 25
	txsPerSender := 12 // 300 signed transfers
	if !testing.Short() {
		txsPerSender = 20 // 500 signed transfers
	}

	senders := make([]*crypto.Wallet, numSenders)
	recipient, _ := crypto.NewWallet()

	genCfg := core.DefaultGenesisConfig([][crypto.AddressSize]byte{valWallet.Address})
	for i := 0; i < numSenders; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatalf("sender wallet %d: %v", i, err)
		}
		senders[i] = w
		genCfg.Allocations[w.Address] = 1_000 * core.OneONXC
	}
	genesis := genCfg.Build()

	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	pool := mempool.New(numSenders * txsPerSender)
	eng := consensus.NewEngine(valWallet.Address, valWallet.PublicKey, valWallet.PrivateKey, vs, st, pool, genesis, nil, nil)

	// Concurrently sign and admit burst transactions.
	var (
		wg       sync.WaitGroup
		admitted atomic.Int64
	)
	for i := 0; i < numSenders; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w := senders[idx]
			for nonce := uint64(0); nonce < uint64(txsPerSender); nonce++ {
				// Vary gas price slightly to exercise priority ordering & EIP-1559 headroom.
				gasPrice := core.InitialBaseFee * 2
				if idx%3 == 0 {
					gasPrice = core.InitialBaseFee * 4
				}
				tx := core.NewTransfer(w.Address, recipient.Address, w.PublicKey, nonce, core.OneONXC/10, gasPrice)
				if err := tx.Sign(w.PrivateKey); err != nil {
					t.Errorf("sign sender %d nonce %d: %v", idx, nonce, err)
					return
				}
				if err := pool.Add(tx); err != nil {
					t.Errorf("pool.Add sender %d nonce %d: %v", idx, nonce, err)
					return
				}
				admitted.Add(1)
			}
		}(i)
	}
	wg.Wait()

	totalExpected := int64(numSenders * txsPerSender)
	if admitted.Load() != totalExpected {
		t.Fatalf("admitted %d != expected %d", admitted.Load(), totalExpected)
	}

	// Produce blocks until all burst transactions are committed.
	var totalIncluded, totalBurned, totalRewards uint64
	var sawHighFee bool
	for h := uint64(1); pool.Len() > 0 && h < 50; h++ {
		blk, snap, err := eng.BuildBlock(h)
		if err != nil {
			t.Fatalf("BuildBlock h=%d: %v", h, err)
		}
		if err := eng.Commit(blk, snap); err != nil {
			t.Fatalf("Commit h=%d: %v", h, err)
		}
		totalIncluded += uint64(len(blk.Txs))
		totalBurned += blk.Header.BurnedFees
		totalRewards += core.BlockReward(h)
		if blk.Header.BaseFee > core.InitialBaseFee {
			sawHighFee = true
		}
	}

	if totalIncluded != uint64(totalExpected) {
		t.Fatalf("committed tx count %d != expected burst %d (remaining in pool=%d)", totalIncluded, totalExpected, pool.Len())
	}

	// Verify EIP-1559 fee contraction during subsequent empty blocks.
	_ = sawHighFee
	prevTip := eng.BlockByHeight(eng.Height() - 1)
	emptyStartH := eng.Height()
	for i := uint64(0); i < 5; i++ {
		blk, snap, err := eng.BuildBlock(emptyStartH + i)
		if err != nil {
			t.Fatalf("empty BuildBlock: %v", err)
		}
		if err := eng.Commit(blk, snap); err != nil {
			t.Fatalf("empty Commit: %v", err)
		}
		totalRewards += core.BlockReward(emptyStartH + i)
	}
	finalTip := eng.BlockByHeight(eng.Height() - 1)
	if prevTip.Header.BaseFee > core.MinBaseFee && finalTip.Header.BaseFee >= prevTip.Header.BaseFee {
		t.Fatalf("expected EIP-1559 BaseFee to decrease on empty blocks: before=%d after=%d", prevTip.Header.BaseFee, finalTip.Header.BaseFee)
	}

	// Verify exact supply conservation across validator, all senders, and recipient.
	var actualSum uint64
	actualSum += st.GetAccount(valWallet.Address).Balance
	actualSum += st.GetAccount(recipient.Address).Balance
	for _, w := range senders {
		actualSum += st.GetAccount(w.Address).Balance
	}
	expectedSupply := core.GenesisPremine + (uint64(numSenders) * 1_000 * core.OneONXC) + totalRewards - totalBurned
	if actualSum != expectedSupply {
		t.Fatalf("supply conservation violated: sum=%d expected=%d (burned=%d rewards=%d)", actualSum, expectedSupply, totalBurned, totalRewards)
	}
}
