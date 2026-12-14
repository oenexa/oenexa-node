package consensus_test

import (
	"context"
	"io"
	"log"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

type benchValNode struct {
	wallet *crypto.Wallet
	st     *state.DB
	pool   *mempool.Mempool
	eng    *consensus.Engine
}

func setup4ValConsensusBench(tb testing.TB, txCount int) ([]*benchValNode, *core.Block, []*core.Transaction) {
	tb.Helper()
	valWallets := make([]*crypto.Wallet, 4)
	valAddrs := make([][crypto.AddressSize]byte, 4)
	validators := make([]*consensus.Validator, 4)
	for i := 0; i < 4; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			tb.Fatalf("validator wallet %d: %v", i, err)
		}
		valWallets[i] = w
		valAddrs[i] = w.Address
		validators[i] = &consensus.Validator{
			Address:     w.Address,
			PublicKey:   w.PublicKey,
			VotingPower: 1,
		}
	}
	vs, err := consensus.NewValidatorSet(validators)
	if err != nil {
		tb.Fatalf("NewValidatorSet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig(valAddrs)
	sender, err := crypto.NewWallet()
	if err != nil {
		tb.Fatalf("sender wallet: %v", err)
	}
	recipient, err := crypto.NewWallet()
	if err != nil {
		tb.Fatalf("recipient wallet: %v", err)
	}
	genCfg.Allocations[sender.Address] = 10_000 * core.OneONXC
	genesis := genCfg.Build()

	txs := make([]*core.Transaction, txCount)
	for i := 0; i < txCount; i++ {
		tx := core.NewTransfer(sender.Address, recipient.Address, sender.PublicKey, uint64(i), core.OneONXC/100, core.InitialBaseFee) // #nosec G115 -- loop index >= 0
		if err := tx.Sign(sender.PrivateKey); err != nil {
			tb.Fatalf("sign tx %d: %v", i, err)
		}
		txs[i] = tx
	}

	nodes := make([]*benchValNode, 4)
	for i := 0; i < 4; i++ {
		st := state.NewStateDB()
		for addr, bal := range genCfg.Allocations {
			st.SetAccount(addr, &state.Account{Balance: bal})
		}
		pool := mempool.New(txCount + 128)
		eng := consensus.NewEngine(valWallets[i].Address, valWallets[i].PublicKey, valWallets[i].PrivateKey, vs, st, pool, genesis, nil, nil)
		nodes[i] = &benchValNode{wallet: valWallets[i], st: st, pool: pool, eng: eng}
	}
	return nodes, genesis, txs
}

// BenchmarkBFT_ConsensusFinality_4Validators measures full 4-validator BFT round finality
// (proposal assembly + proposal validation + 2 quorum vote rounds + block commit) for 25 signed transfers.
func BenchmarkBFT_ConsensusFinality_4Validators(b *testing.B) {
	origLog := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(origLog)
	const txCount = 25
	b.ReportAllocs()
	var totalRound time.Duration
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		nodes, _, txs := setup4ValConsensusBench(b, txCount)
		for _, tx := range txs {
			if err := nodes[1].pool.Add(tx); err != nil {
				b.Fatalf("pool.Add: %v", err)
			}
		}
		propCh := make(chan *core.Block, 4)
		voteCh := make(chan *consensus.Vote, 64)
		for idx, n := range nodes {
			nodeIdx := idx
			n.eng.OnBlockBroadcast = func(blk *core.Block) {
				if nodeIdx == 1 {
					propCh <- blk
				}
			}
			n.eng.OnVoteBroadcast = func(v *consensus.Vote) {
				voteCh <- v
			}
		}

		b.StartTimer()
		t0 := time.Now()
		// Height 1 proposer is validator index 1.
		if err := nodes[1].eng.Step(context.Background()); err != nil {
			b.Fatalf("proposer Step: %v", err)
		}
		blk := <-propCh
		for idx, n := range nodes {
			if idx != 1 {
				if err := n.eng.ProcessProposal(blk); err != nil {
					b.Fatalf("ProcessProposal[%d]: %v", idx, err)
				}
			}
		}
		for drained := false; !drained; {
			select {
			case v := <-voteCh:
				for _, n := range nodes {
					if v.Voter == n.wallet.Address {
						continue
					}
					if err := n.eng.ProcessVote(v); err != nil {
						b.Fatalf("ProcessVote: %v", err)
					}
				}
			default:
				drained = true
			}
		}
		for idx, n := range nodes {
			if n.eng.Height() < 2 {
				b.Fatalf("validator %d failed to reach height 2 (got %d)", idx, n.eng.Height())
			}
		}
		totalRound += time.Since(t0)
	}
	if secs := totalRound.Seconds(); secs > 0 {
		b.ReportMetric(float64(b.N*txCount)/secs, "tx/s")
		b.ReportMetric(secs*1000/float64(b.N), "ms/finality")
	}
}

// BenchmarkBFT_VoteSignAndVerify measures raw ML-DSA-65 BFT vote sign+verify cost.
func BenchmarkBFT_VoteSignAndVerify(b *testing.B) {
	w, err := crypto.NewWallet()
	if err != nil {
		b.Fatalf("NewWallet: %v", err)
	}
	v := &consensus.Vote{
		Type:      consensus.VotePrecommit,
		Height:    100,
		Round:     0,
		BlockHash: crypto.Hash256([]byte("bench-block")),
		Voter:     w.Address,
		PublicKey: w.PublicKey,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := v.Sign(w.PrivateKey); err != nil {
			b.Fatalf("Sign: %v", err)
		}
		if err := v.Verify(); err != nil {
			b.Fatalf("Verify: %v", err)
		}
	}
}
