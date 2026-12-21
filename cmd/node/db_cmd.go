package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/node"
)

var (
	flagDBBackupOut  string
	flagDBBackupFrom string
	flagDBRetain     uint64
)

func resolveDBConfig(dataDirOverride string) (*config.Config, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	if dataDirOverride != "" {
		cfg.Node.DataDir = dataDirOverride
	} else if flagDataDir != "" {
		cfg.Node.DataDir = flagDataDir
	}
	return cfg, nil
}

func runDBBackup(dataDir, outDir string) error {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return err
	}
	return node.BackupNodeData(cfg, outDir)
}

func runDBRestore(dataDir, srcDir string) error {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return err
	}
	return node.RestoreNodeData(srcDir, cfg)
}

func runDBVerify(dataDir string) error {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return err
	}
	return node.VerifyNodeData(cfg)
}

func runDBReindex(dataDir string) (uint64, error) {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return 0, err
	}
	return node.ReindexNodeData(cfg)
}

func runDBPrune(dataDir string, retain uint64) (int, error) {
	cfg, err := resolveDBConfig(dataDir)
	if err != nil {
		return 0, err
	}
	return node.PruneNodeData(cfg, retain)
}

var dbCmd = &cobra.Command{
	Use:   "db",
	Short: "Offline database backup, restore, integrity verification, and reindex",
}

var dbBackupCmd = &cobra.Command{
	Use:   "backup",
	Short: "Create checksummed point-in-time backups of blocks and state DBs",
	RunE: func(_ *cobra.Command, _ []string) error {
		if strings.TrimSpace(flagDBBackupOut) == "" {
			return errors.New("--out directory is required")
		}
		if err := runDBBackup("", flagDBBackupOut); err != nil {
			return err
		}
		fmt.Printf("✓ Database backup written to %s\n", flagDBBackupOut)
		return nil
	},
}

var dbRestoreCmd = &cobra.Command{
	Use:   "restore",
	Short: "Verify checksums and restore blocks and state DBs from a backup",
	RunE: func(_ *cobra.Command, _ []string) error {
		if strings.TrimSpace(flagDBBackupFrom) == "" {
			return errors.New("--from directory is required")
		}
		if err := runDBRestore("", flagDBBackupFrom); err != nil {
			return err
		}
		fmt.Printf("✓ Database restored cleanly from %s\n", flagDBBackupFrom)
		return nil
	},
}

var dbVerifyCmd = &cobra.Command{
	Use:   "verify",
	Short: "Verify stored block hashes, chain linkage, and tip state root",
	RunE: func(_ *cobra.Command, _ []string) error {
		if err := runDBVerify(""); err != nil {
			return err
		}
		fmt.Println("✓ Chain & state database integrity verified")
		return nil
	},
}

var dbReindexCmd = &cobra.Command{
	Use:   "reindex",
	Short: "Migrate schema and rebuild height/tx/receipt indexes",
	RunE: func(_ *cobra.Command, _ []string) error {
		tipH, err := runDBReindex("")
		if err != nil {
			return err
		}
		fmt.Printf("✓ Reindexed storage up to height %d\n", tipH)
		return nil
	},
}

var dbPruneCmd = &cobra.Command{
	Use:   "prune",
	Short: "Prune historical blocks older than --retain blocks behind tip (preserves genesis)",
	RunE: func(_ *cobra.Command, _ []string) error {
		pruned, err := runDBPrune("", flagDBRetain)
		if err != nil {
			return err
		}
		fmt.Printf("✓ Pruned %d historical block(s)\n", pruned)
		return nil
	},
}

func init() {
	dbBackupCmd.Flags().StringVar(&flagDBBackupOut, "out", "", "destination directory for checksummed DB backups")
	dbRestoreCmd.Flags().StringVar(&flagDBBackupFrom, "from", "", "source backup directory")
	dbPruneCmd.Flags().Uint64Var(&flagDBRetain, "retain", 10_000, "number of recent blocks to preserve behind tip")
	dbCmd.AddCommand(dbBackupCmd)
	dbCmd.AddCommand(dbRestoreCmd)
	dbCmd.AddCommand(dbVerifyCmd)
	dbCmd.AddCommand(dbReindexCmd)
	dbCmd.AddCommand(dbPruneCmd)
}
