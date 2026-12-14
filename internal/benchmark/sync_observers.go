package benchmark

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/storage"
)

func benchObserverBlockSync(
	ctx context.Context, dir, prodAddr string, prodPeer peer.ID,
	genesis *core.Block, allocs map[[crypto.AddressSize]byte]uint64,
	vs *consensus.ValidatorSet, targetTip uint64,
) (float64, error) {
	obsCtx, obsCancel := context.WithTimeout(ctx, 20*time.Second)
	defer obsCancel()

	bdb, sdb, eng, p2pN, syncer, err := setupObserverNode(obsCtx, dir, genesis, allocs, vs)
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = p2pN.Close()
		_ = bdb.Close()
		_ = sdb.Close()
	}()

	if err := p2pN.Connect(obsCtx, prodAddr); err != nil {
		return 0, fmt.Errorf("observer block-sync connect: %w", err)
	}

	t0 := time.Now()
	for eng.Height() <= targetTip {
		prevH := eng.Height()
		res, rErr := p2pN.RequestSync(obsCtx, prodPeer, p2p.SyncReq{FromHeight: prevH, MaxCount: 64})
		if rErr != nil {
			return 0, fmt.Errorf("RequestSync h=%d: %w", prevH, rErr)
		}
		if len(res.Blocks) == 0 {
			return 0, fmt.Errorf("RequestSync returned 0 blocks at h=%d", prevH)
		}
		syncer.ApplyBlocks(res.Blocks)
		if eng.Height() <= prevH {
			return 0, fmt.Errorf("ApplyBlocks stalled at h=%d", prevH)
		}
	}
	return time.Since(t0).Seconds() * 1000, nil
}

func benchObserverSnapshotSync(
	ctx context.Context, dir, prodAddr string, prodPeer peer.ID,
	genesis *core.Block, allocs map[[crypto.AddressSize]byte]uint64,
	vs *consensus.ValidatorSet, targetTip uint64,
) (int, float64, error) {
	obsCtx, obsCancel := context.WithTimeout(ctx, 20*time.Second)
	defer obsCancel()

	bdb, sdb, eng, p2pN, syncer, err := setupObserverNode(obsCtx, dir, genesis, allocs, vs)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		_ = p2pN.Close()
		_ = bdb.Close()
		_ = sdb.Close()
	}()

	if err := p2pN.Connect(obsCtx, prodAddr); err != nil {
		return 0, 0, fmt.Errorf("observer snapshot-sync connect: %w", err)
	}

	t0 := time.Now()
	raw, err := p2pN.RequestSnapshot(obsCtx, prodPeer)
	if err != nil {
		return 0, 0, fmt.Errorf("RequestSnapshot: %w", err)
	}
	var bundle storage.StateSnapshotBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return 0, 0, fmt.Errorf("decode snapshot bundle: %w", err)
	}
	if err := syncer.ApplySnapshotBundle(&bundle, eng.Height()); err != nil {
		return 0, 0, fmt.Errorf("ApplySnapshotBundle: %w", err)
	}
	elapsedMs := time.Since(t0).Seconds() * 1000

	if eng.Height() != targetTip+1 {
		return 0, 0, fmt.Errorf("snapshot observer height %d != expected %d", eng.Height(), targetTip+1)
	}
	return len(raw), elapsedMs, nil
}
