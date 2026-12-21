package storage

import (
	"bytes"
	"crypto/sha3"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/util"
)

var (
	backupMagic = []byte("ONXDBBK1")
	syncWrite   = &opt.WriteOptions{Sync: true}
)

// DB is a thin wrapper around a LevelDB instance.
// All higher-level stores (BlockStore, StateStore) embed a *DB.
type DB struct {
	db *leveldb.DB
}

// Open opens (or creates) a LevelDB database at path.
func Open(path string) (*DB, error) {
	ldb, err := leveldb.OpenFile(path, nil)
	if err != nil {
		return nil, fmt.Errorf("open leveldb %s: %w", path, err)
	}
	return &DB{db: ldb}, nil
}

// Close releases all held resources.
func (d *DB) Close() error { return d.db.Close() }

// Put stores key → value.
func (d *DB) Put(key, value []byte) error { return d.db.Put(key, value, nil) }

// PutSync stores key → value with fsync durability.
func (d *DB) PutSync(key, value []byte) error { return d.db.Put(key, value, syncWrite) }

// Get returns the value for key, or (nil, nil) when the key does not exist.
func (d *DB) Get(key []byte) ([]byte, error) {
	val, err := d.db.Get(key, nil)
	if err == leveldb.ErrNotFound {
		return nil, nil
	}
	return val, err
}

// Has reports whether key exists in the database.
func (d *DB) Has(key []byte) (bool, error) { return d.db.Has(key, nil) }

// Delete removes key from the database.
func (d *DB) Delete(key []byte) error { return d.db.Delete(key, nil) }

// NewBatch returns a fresh write batch.
func (d *DB) NewBatch() *leveldb.Batch { return new(leveldb.Batch) }

// Write commits a batch atomically.
func (d *DB) Write(batch *leveldb.Batch) error { return d.db.Write(batch, nil) }

// WriteSync commits a batch atomically with fsync durability guarantees.
func (d *DB) WriteSync(batch *leveldb.Batch) error { return d.db.Write(batch, syncWrite) }

// Compact triggers a full LevelDB compaction pass to reclaim space after pruning.
func (d *DB) Compact() error { return d.db.CompactRange(util.Range{}) }

// IterPrefix calls fn for every key-value pair whose key starts with prefix.
// Iteration stops early if fn returns a non-nil error.
func (d *DB) IterPrefix(prefix []byte, fn func(key, val []byte) error) error {
	iter := d.db.NewIterator(util.BytesPrefix(prefix), nil)
	defer iter.Release()
	for iter.Next() {
		// Copy key/value — they are only valid for the life of the iterator.
		k := make([]byte, len(iter.Key()))
		v := make([]byte, len(iter.Value()))
		copy(k, iter.Key())
		copy(v, iter.Value())
		if err := fn(k, v); err != nil {
			return err
		}
	}
	return iter.Error()
}

// IterPrefixReverse calls fn for every key-value pair whose key starts with prefix
// in reverse lexicographical order. Iteration stops early if fn returns a non-nil error.
func (d *DB) IterPrefixReverse(prefix []byte, fn func(key, val []byte) error) error {
	iter := d.db.NewIterator(util.BytesPrefix(prefix), nil)
	defer iter.Release()
	for ok := iter.Last(); ok; ok = iter.Prev() {
		k := make([]byte, len(iter.Key()))
		v := make([]byte, len(iter.Value()))
		copy(k, iter.Key())
		copy(v, iter.Value())
		if err := fn(k, v); err != nil {
			return err
		}
	}
	return iter.Error()
}

// Backup writes a consistent point-in-time snapshot of all keys and values to dstPath
// with a trailing SHA-3-256 integrity checksum, fsynced and atomically renamed.
func (d *DB) Backup(dstPath string) error {
	if d == nil || d.db == nil {
		return errors.New("storage: nil db for backup")
	}
	snap, err := d.db.GetSnapshot()
	if err != nil {
		return fmt.Errorf("storage: get snapshot: %w", err)
	}
	defer snap.Release()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return fmt.Errorf("storage: backup mkdir: %w", err)
	}
	tmpPath := dstPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- atomic temp file alongside destination backup path
	if err != nil {
		return fmt.Errorf("storage: create backup file: %w", err)
	}
	cleanup := func(e error) error {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return e
	}

	h := sha3.New256()
	mw := io.MultiWriter(f, h)
	if _, err := mw.Write(backupMagic); err != nil {
		return cleanup(err)
	}

	var lenBuf [4]byte
	iter := snap.NewIterator(nil, nil)
	for iter.Next() {
		k := iter.Key()
		v := iter.Value()
		if len(k) > math.MaxUint32 || len(v) > math.MaxUint32 {
			iter.Release()
			return cleanup(errors.New("storage: key or value exceeds max backup record size"))
		}
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(k))) // #nosec G115 -- checked <= MaxUint32
		if _, err := mw.Write(lenBuf[:]); err != nil {
			iter.Release()
			return cleanup(err)
		}
		if _, err := mw.Write(k); err != nil {
			iter.Release()
			return cleanup(err)
		}
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(v))) // #nosec G115 -- checked <= MaxUint32
		if _, err := mw.Write(lenBuf[:]); err != nil {
			iter.Release()
			return cleanup(err)
		}
		if _, err := mw.Write(v); err != nil {
			iter.Release()
			return cleanup(err)
		}
	}
	iterErr := iter.Error()
	iter.Release()
	if iterErr != nil {
		return cleanup(fmt.Errorf("storage: snapshot iteration: %w", iterErr))
	}

	// End-of-stream marker (0xFFFFFFFF).
	binary.BigEndian.PutUint32(lenBuf[:], math.MaxUint32)
	if _, err := mw.Write(lenBuf[:]); err != nil {
		return cleanup(err)
	}
	if _, err := f.Write(h.Sum(nil)); err != nil {
		return cleanup(err)
	}
	if err := f.Sync(); err != nil {
		return cleanup(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, dstPath)
}

// RestoreBackup verifies the SHA-3-256 checksum of backupPath and restores the full
// snapshot into a clean LevelDB directory at dstDBDir via an atomic staging swap.
func RestoreBackup(backupPath, dstDBDir string) error {
	raw, err := os.ReadFile(backupPath) // #nosec G304 -- caller-supplied backup archive path
	if err != nil {
		return fmt.Errorf("storage: read backup %s: %w", backupPath, err)
	}
	minLen := len(backupMagic) + 4 + 32
	if len(raw) < minLen || !bytes.Equal(raw[:len(backupMagic)], backupMagic) {
		return errors.New("storage: invalid backup header magic")
	}

	payload := raw[:len(raw)-32]
	expectedSum := raw[len(raw)-32:]
	actualSum := sha3.Sum256(payload)
	if !bytes.Equal(actualSum[:], expectedSum) {
		return errors.New("storage: backup checksum mismatch (corrupt or tampered file)")
	}

	stageDir := dstDBDir + ".restore_tmp"
	_ = os.RemoveAll(stageDir)
	rdb, err := Open(stageDir)
	if err != nil {
		return fmt.Errorf("storage: open staging restore db: %w", err)
	}

	off := len(backupMagic)
	batch := rdb.NewBatch()
	const batchLimit = 4096
	inBatch := 0

	for off+4 <= len(payload) {
		kLen := binary.BigEndian.Uint32(payload[off : off+4])
		off += 4
		if kLen == math.MaxUint32 {
			break
		}
		if kLen > 64*1024*1024 || off+int(kLen)+4 > len(payload) {
			_ = rdb.Close()
			_ = os.RemoveAll(stageDir)
			return errors.New("storage: corrupt backup key record")
		}
		k := payload[off : off+int(kLen)]
		off += int(kLen)

		vLen := binary.BigEndian.Uint32(payload[off : off+4])
		off += 4
		if vLen > 128*1024*1024 || off+int(vLen) > len(payload) {
			_ = rdb.Close()
			_ = os.RemoveAll(stageDir)
			return errors.New("storage: corrupt backup value record")
		}
		v := payload[off : off+int(vLen)]
		off += int(vLen)

		batch.Put(k, v)
		inBatch++
		if inBatch >= batchLimit {
			if err := rdb.WriteSync(batch); err != nil {
				_ = rdb.Close()
				_ = os.RemoveAll(stageDir)
				return fmt.Errorf("storage: write restored batch: %w", err)
			}
			batch.Reset()
			inBatch = 0
		}
	}
	if inBatch > 0 {
		if err := rdb.WriteSync(batch); err != nil {
			_ = rdb.Close()
			_ = os.RemoveAll(stageDir)
			return fmt.Errorf("storage: write final restored batch: %w", err)
		}
	}
	if off != len(payload) {
		_ = rdb.Close()
		_ = os.RemoveAll(stageDir)
		return errors.New("storage: trailing unparsed bytes in backup")
	}
	if err := rdb.Close(); err != nil {
		_ = os.RemoveAll(stageDir)
		return err
	}

	if _, err := os.Stat(dstDBDir); err == nil {
		oldDir := dstDBDir + ".restore_bak"
		_ = os.RemoveAll(oldDir)
		if err := os.Rename(dstDBDir, oldDir); err != nil {
			_ = os.RemoveAll(stageDir)
			return fmt.Errorf("storage: rotate old db dir: %w", err)
		}
		if err := os.Rename(stageDir, dstDBDir); err != nil {
			_ = os.Rename(oldDir, dstDBDir)
			return fmt.Errorf("storage: promote restored db dir: %w", err)
		}
		_ = os.RemoveAll(oldDir)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dstDBDir), 0o700); err != nil {
		_ = os.RemoveAll(stageDir)
		return err
	}
	return os.Rename(stageDir, dstDBDir)
}
