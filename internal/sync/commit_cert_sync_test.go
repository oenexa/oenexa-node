package sync

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

type syncTestVal struct {
	addr [crypto.AddressSize]byte
	pub  []byte
	priv []byte
}

func seedSyncState(genCfg *core.GenesisConfig) *state.DB {
	st := state.NewStateDB()
	for addr, bal := range genCfg.Allocations {
		st.Credit(addr, bal)
	}
	st.CommitRoot()
	return st
}

func makeSyncValidators(t *testing.T, n int) ([]syncTestVal, *consensus.ValidatorSet, *core.GenesisConfig, *core.Block) {
	t.Helper()
	vals := make([]syncTestVal, n)
	vsSlice := make([]*consensus.Validator, n)
	addrs := make([][crypto.AddressSize]byte, n)
	for i := 0; i < n; i++ {
		w, err := crypto.NewWallet()
		if err != nil {
			t.Fatalf("NewWallet(%d): %v", i, err)
		}
		addrs[i] = w.Address
		vals[i] = syncTestVal{addr: w.Address, pub: w.PublicKey, priv: w.PrivateKey}
		vsSlice[i] = &consensus.Validator{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 100}
	}
	vs, err := consensus.NewValidatorSet(vsSlice)
	if err != nil {
		t.Fatalf("NewValidatorSet: %v", err)
	}
	genCfg := core.DefaultGenesisConfig(addrs)
	genCfg.Timestamp = time.Now().Add(-30 * time.Second).UnixNano()
	return vals, vs, genCfg, genCfg.Build()
}

func attachQuorumCert(t *testing.T, vals []syncTestVal, blk *core.Block, count int) {
	t.Helper()
	votes := make(map[string]*consensus.Vote, count)
	for i := 0; i < count; i++ {
		v := &consensus.Vote{
			ChainID:   core.ChainID,
			Type:      consensus.VotePrecommit,
			Height:    blk.Header.Height,
			Round:     0,
			BlockHash: blk.Hash,
			Voter:     vals[i].addr,
			PublicKey: vals[i].pub,
		}
		if err := v.Sign(vals[i].priv); err != nil {
			t.Fatalf("Sign precommit %d: %v", i, err)
		}
		votes[crypto.ToHex(vals[i].addr)] = v
	}
	blk.CommitVotes = consensus.BuildCommitVotes(votes)
}

func TestSyncer_MultiValidatorRequiresCommitCertForBlocksAndSnapshots(t *testing.T) {
	vals, vs, genCfg, genesis := makeSyncValidators(t, 4)

	proposerSt := seedSyncState(genCfg)
	blk1 := &core.Block{
		Header: core.BlockHeader{
			Version:       core.ProtocolVersion,
			Height:        1,
			PrevHash:      genesis.Hash,
			MerkleRoot:    core.EmptyMerkleRoot(),
			Timestamp:     genesis.Header.Timestamp + int64(2*time.Second),
			ValidatorAddr: vals[0].addr,
			GasLimit:      core.BlockGasLimit,
			BaseFee:       core.NextBaseFee(genesis.Header.BaseFee, genesis.Header.GasUsed),
		},
	}
	snap := proposerSt.Snapshot()
	if _, err := state.ApplyBlock(snap, blk1, blk1.Header.ValidatorAddr, nil); err != nil {
		t.Fatalf("ApplyBlock: %v", err)
	}
	blk1.Header.StateRoot = snap.PreviewRoot()
	blk1.Hash = blk1.ComputeHash()
	if err := blk1.SignHeader(vals[0].priv); err != nil {
		t.Fatalf("SignHeader: %v", err)
	}

	bdb, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open block db: %v", err)
	}
	defer func() { _ = bdb.Close() }()
	bs := storage.NewBlockStore(bdb)
	if err := bs.PutBlock(genesis); err != nil {
		t.Fatalf("PutBlock genesis: %v", err)
	}

	sdb, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open state db: %v", err)
	}
	defer func() { _ = sdb.Close() }()
	ss := storage.NewStateStore(sdb)

	// Seed a stale bogus account into follower's persisted stateStore to verify snapshot hydration clears stale state.
	staleSt := seedSyncState(genCfg)
	var staleAddr [crypto.AddressSize]byte
	staleAddr[0] = 0xFE
	staleSt.Credit(staleAddr, 999_999)
	if err := ss.SaveState(staleSt); err != nil {
		t.Fatalf("SaveState stale: %v", err)
	}

	followerSt := seedSyncState(genCfg)
	eng := consensus.NewEngine(vals[3].addr, vals[3].pub, vals[3].priv, vs, followerSt, mempool.New(100), genesis, nil, nil)
	syncer := New(eng, followerSt, bs, nil, nil, vals[0].pub)
	syncer.SetValidatorSet(vs)
	syncer.SetStateStore(ss)
	syncer.SetRequireCommitCert(true)

	// 1. Block without CommitVotes MUST be rejected when requireCommitCert=true.
	syncer.ApplyBlocks([]*core.Block{blk1})
	if eng.Height() != 1 {
		t.Fatalf("expected uncertified block to be rejected; height=%d", eng.Height())
	}

	// 2. Attach 3/4 quorum certificate -> block MUST be accepted.
	attachQuorumCert(t, vals, blk1, 3)
	syncer.ApplyBlocks([]*core.Block{blk1})
	if eng.Height() != 2 {
		t.Fatalf("expected >2/3 certified block to commit; height=%d", eng.Height())
	}

	// 3. Build a snapshot bundle at height 2.
	blk2 := &core.Block{
		Header: core.BlockHeader{
			Version:       core.ProtocolVersion,
			Height:        2,
			PrevHash:      blk1.Hash,
			MerkleRoot:    core.EmptyMerkleRoot(),
			Timestamp:     blk1.Header.Timestamp + int64(2*time.Second),
			ValidatorAddr: vals[1].addr,
			GasLimit:      core.BlockGasLimit,
			BaseFee:       core.NextBaseFee(blk1.Header.BaseFee, blk1.Header.GasUsed),
		},
	}
	if _, err := state.ApplyBlock(snap, blk2, blk2.Header.ValidatorAddr, nil); err != nil {
		t.Fatalf("ApplyBlock height 2: %v", err)
	}
	blk2.Header.StateRoot = snap.PreviewRoot()
	blk2.Hash = blk2.ComputeHash()
	if err := blk2.SignHeader(vals[1].priv); err != nil {
		t.Fatalf("SignHeader 2: %v", err)
	}

	pbdb, _ := storage.Open(t.TempDir())
	defer func() { _ = pbdb.Close() }()
	psdb, _ := storage.Open(t.TempDir())
	defer func() { _ = psdb.Close() }()
	pbs := storage.NewBlockStore(pbdb)
	pss := storage.NewStateStore(psdb)
	_ = pbs.PutBlock(genesis)
	_ = pbs.PutBlock(blk1)
	_ = pbs.PutBlock(blk2)
	_ = pbs.UpdateTip(2, blk2.Hash)
	_ = pss.SaveState(snap)
	consBytes, err := consensus.MarshalConsensusSnapshot(vs, nil)
	if err != nil {
		t.Fatalf("ExportConsensusSnapshot: %v", err)
	}
	_ = pss.SaveConsensusSnapshot(consBytes)

	bundle, err := storage.ExportStateSnapshot(pbs, pss)
	if err != nil {
		t.Fatalf("ExportStateSnapshot: %v", err)
	}

	// Uncertified snapshot bundle MUST fail.
	if err := syncer.ApplySnapshotBundle(bundle, 1); err == nil {
		t.Fatal("expected uncertified multi-validator snapshot bundle to fail")
	}

	// Attach 3/4 quorum certificate to snapshot block -> MUST succeed and clear stale persisted account!
	attachQuorumCert(t, vals, bundle.Block, 3)
	if err := syncer.ApplySnapshotBundle(bundle, 1); err != nil {
		t.Fatalf("expected certified snapshot bundle to succeed, got: %v", err)
	}
	reloaded, err := ss.LoadState()
	if err != nil {
		t.Fatalf("LoadState after snapshot: %v", err)
	}
	if bal := reloaded.GetBalance(staleAddr); bal != 0 {
		t.Fatalf("stale persisted account survived snapshot hydration: balance=%d", bal)
	}
}
