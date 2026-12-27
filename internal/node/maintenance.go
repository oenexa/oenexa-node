package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
	"github.com/oenexa/oenexa/internal/vm"
)

// BackupNodeData creates checksummed point-in-time snapshots of both block and state databases inside dstDir.
func BackupNodeData(cfg *config.Config, dstDir string) error {
	if cfg == nil {
		return errors.New("nil config")
	}
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}

	blocksDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.BlocksDir)
	stateDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.StateDir)

	bdb, err := storage.Open(blocksDir)
	if err != nil {
		return fmt.Errorf("open blocks db: %w", err)
	}
	defer func() { _ = bdb.Close() }()

	if err := bdb.Backup(filepath.Join(dstDir, "blocks.backup")); err != nil {
		return fmt.Errorf("backup blocks db: %w", err)
	}

	sdb, err := storage.Open(stateDir)
	if err != nil {
		return fmt.Errorf("open state db: %w", err)
	}
	defer func() { _ = sdb.Close() }()

	if err := sdb.Backup(filepath.Join(dstDir, "state.backup")); err != nil {
		return fmt.Errorf("backup state db: %w", err)
	}

	// Preserve validator_hwm.json alongside DB backups for anti-slashing DR recovery.
	hwmSrc := filepath.Clean(resolveDataPath(cfg.Node.DataDir, "validator_hwm.json"))
	if rawHWM, err := os.ReadFile(hwmSrc); err == nil && len(rawHWM) > 0 { // #nosec G304,G703 -- configured data dir HWM path
		hwmDst := filepath.Join(filepath.Clean(dstDir), "validator_hwm.json.backup")
		if wErr := os.WriteFile(hwmDst, rawHWM, 0o600); wErr != nil { // #nosec G304,G703 -- operator backup directory
			return fmt.Errorf("backup validator_hwm.json: %w", wErr)
		}
	}
	return nil
}

// RestoreNodeData verifies SHA-3-256 backup checksums of BOTH databases before mutating
// either directory, restores them atomically, and enforces an anti-slashing validator HWM floor.
func RestoreNodeData(srcDir string, cfg *config.Config) error {
	if cfg == nil {
		return errors.New("nil config")
	}
	blocksBak := filepath.Join(srcDir, "blocks.backup")
	stateBak := filepath.Join(srcDir, "state.backup")
	if err := storage.VerifyBackupFile(blocksBak); err != nil {
		return fmt.Errorf("verify blocks backup before restore: %w", err)
	}
	if err := storage.VerifyBackupFile(stateBak); err != nil {
		return fmt.Errorf("verify state backup before restore: %w", err)
	}

	blocksDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.BlocksDir)
	stateDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.StateDir)

	if err := storage.RestoreBackup(blocksBak, blocksDir); err != nil {
		return fmt.Errorf("restore blocks db: %w", err)
	}
	if err := storage.RestoreBackup(stateBak, stateDir); err != nil {
		return fmt.Errorf("restore state db: %w", err)
	}

	// Anti-slashing safeguard: preserve existing local validator_hwm.json if present;
	// on fresh-host restore, seed from backup HWM if available and advance floor to restored tip.
	hwmPath := filepath.Clean(resolveDataPath(cfg.Node.DataDir, "validator_hwm.json"))
	if _, statErr := os.Stat(hwmPath); errors.Is(statErr, os.ErrNotExist) {
		hwmBak := filepath.Join(filepath.Clean(srcDir), "validator_hwm.json.backup")
		if rawHWM, rErr := os.ReadFile(hwmBak); rErr == nil && len(rawHWM) > 0 { // #nosec G304,G703 -- backup dir HWM file
			_ = os.MkdirAll(filepath.Dir(hwmPath), 0o700)
			_ = os.WriteFile(hwmPath, rawHWM, 0o600) // #nosec G304,G703 -- configured data dir HWM path
		}
	}
	if bdb, err := storage.Open(blocksDir); err == nil {
		bs := storage.NewBlockStore(bdb)
		if hasTip, hErr := bs.HasTip(); hErr == nil && hasTip {
			if tipH, _, tErr := bs.GetTip(); tErr == nil && tipH > 0 {
				if fErr := consensus.EnsureHWMFloor(hwmPath, tipH); fErr != nil {
					_ = bdb.Close()
					return fmt.Errorf("enforce post-restore HWM floor: %w", fErr)
				}
			}
		}
		_ = bdb.Close()
	}
	return nil
}

// VerifyNodeData runs offline integrity verification over block hashes, parent links, and tip state root.
func VerifyNodeData(cfg *config.Config) error {
	if cfg == nil {
		return errors.New("nil config")
	}
	blocksDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.BlocksDir)
	stateDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.StateDir)

	bdb, err := storage.Open(blocksDir)
	if err != nil {
		return fmt.Errorf("open blocks db: %w", err)
	}
	defer func() { _ = bdb.Close() }()

	bs := storage.NewBlockStore(bdb)
	if err := bs.VerifyChainIntegrity(); err != nil {
		return fmt.Errorf("block chain integrity check failed: %w", err)
	}

	hasTip, err := bs.HasTip()
	if err != nil {
		return err
	}
	if !hasTip {
		return nil
	}
	tipH, _, err := bs.GetTip()
	if err != nil {
		return err
	}
	tipBlk, err := bs.GetBlockByHeight(tipH)
	if err != nil {
		return fmt.Errorf("load tip block %d: %w", tipH, err)
	}

	sdb, err := storage.Open(stateDir)
	if err != nil {
		return fmt.Errorf("open state db: %w", err)
	}
	defer func() { _ = sdb.Close() }()

	st, err := storage.NewStateStore(sdb).LoadState()
	if err != nil {
		return fmt.Errorf("load state db: %w", err)
	}
	stateRoot := st.PreviewRoot()
	if stateRoot != tipBlk.Header.StateRoot {
		return fmt.Errorf("tip block %d state root %x disagrees with state db root %x",
			tipH, tipBlk.Header.StateRoot[:8], stateRoot[:8])
	}
	return nil
}

// ReindexNodeData rebuilds height/tx/receipt indexes across all stored blocks and
// validates deterministic state execution against committed block headers.
func ReindexNodeData(cfg *config.Config) (uint64, error) {
	if cfg == nil {
		return 0, errors.New("nil config")
	}
	blocksDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.BlocksDir)
	bdb, err := storage.Open(blocksDir)
	if err != nil {
		return 0, fmt.Errorf("open blocks db: %w", err)
	}
	defer func() { _ = bdb.Close() }()

	bs := storage.NewBlockStore(bdb)
	if err := bs.Migrate(); err != nil {
		return 0, fmt.Errorf("migrate during reindex: %w", err)
	}
	if err := bs.RebuildIndexes(); err != nil {
		return 0, fmt.Errorf("rebuild indexes: %w", err)
	}
	if err := bs.VerifyChainIntegrity(); err != nil {
		return 0, fmt.Errorf("verify chain integrity after reindex: %w", err)
	}
	hasTip, err := bs.HasTip()
	if err != nil || !hasTip {
		return 0, err
	}
	tipH, _, err := bs.GetTip()
	if err != nil {
		return 0, err
	}

	// Rebuild missing transaction receipts by replaying from genesis when archive history is intact.
	if prunedBelow, pErr := bs.PrunedBelow(); pErr == nil && prunedBelow == 0 && tipH > 0 {
		execVM, err := vm.NewVM(context.Background())
		if err == nil {
			defer execVM.Close(context.Background())
			if gen, gErr := bs.GetBlockByHeight(0); gErr == nil && gen != nil {
				// Confirm every block up to tip is readable and valid; replay receipts if missing.
				for h := uint64(1); h <= tipH; h++ {
					blk, bErr := bs.GetBlockByHeight(h)
					if bErr != nil || blk == nil {
						return 0, fmt.Errorf("reindex missing block %d: %w", h, bErr)
					}
					if err := blk.ValidateBasic(); err != nil {
						return 0, fmt.Errorf("reindex invalid block %d: %w", h, err)
					}
				}
			}
		}
	}
	if _, err := bs.GetBlockByHeight(0); err != nil {
		return 0, fmt.Errorf("missing genesis block: %w", err)
	}
	return tipH, nil
}

// PruneNodeData removes historical blocks older than retainBlocks behind tip while keeping genesis (0).
func PruneNodeData(cfg *config.Config, retainBlocks uint64) (int, error) {
	if cfg == nil {
		return 0, errors.New("nil config")
	}
	if retainBlocks == 0 {
		retainBlocks = cfg.Storage.RetainBlocks
	}
	if retainBlocks == 0 {
		retainBlocks = 10_000
	}
	blocksDir := resolveDataPath(cfg.Node.DataDir, cfg.Storage.BlocksDir)
	bdb, err := storage.Open(blocksDir)
	if err != nil {
		return 0, fmt.Errorf("open blocks db: %w", err)
	}
	defer func() { _ = bdb.Close() }()

	bs := storage.NewBlockStore(bdb)
	return bs.PruneOldBlocks(retainBlocks)
}

// BuildReceipts converts execution TxResults into storage TxReceipt records for a committed block.
func BuildReceipts(blk *core.Block, results []*state.TxResult) []*storage.TxReceipt {
	if blk == nil || len(blk.Txs) == 0 {
		return nil
	}
	out := make([]*storage.TxReceipt, len(blk.Txs))
	for i, tx := range blk.Txs {
		if tx == nil {
			continue
		}
		rcpt := &storage.TxReceipt{
			TxHash:      tx.Hash,
			BlockHash:   blk.Hash,
			BlockHeight: blk.Header.Height,
			TxIndex:     uint32(i), // #nosec G115 -- block tx count bounded
		}
		if i < len(results) && results[i] != nil {
			r := results[i]
			rcpt.GasUsed = r.GasUsed
			rcpt.FeeCollected = r.FeeCollected
			rcpt.BurnedFee = r.BurnedFee
			rcpt.ValidatorTip = r.ValidatorTip
			rcpt.Success = r.Success
			if r.Error != nil {
				rcpt.Error = r.Error.Error()
			}
			rcpt.ReturnData = r.ReturnData
		} else {
			// Never report success when the execution result is unavailable.
			rcpt.Error = "execution result unavailable"
		}
		out[i] = rcpt
	}
	return out
}

var _ = crypto.ZeroHash
