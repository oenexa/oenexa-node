package sync

import (
	"log"
	"math/bits"
	"time"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

// ApplyBlocks validates and applies a slice of blocks received during sync.
// Blocks failing full consensus header, signature, timestamp, BaseFee, MerkleRoot,
// or StateRoot checks are rejected deterministically.
func (s *Syncer) ApplyBlocks(blocks []*core.Block) {
	if s == nil || s.engine == nil {
		return
	}
	s.mu.Lock()
	vs := s.vs
	dm := s.delegationMgr
	pool := s.pool
	stateStore := s.stateStore
	onBlockApplied := s.onBlockApplied
	requireCert := s.requireCommitCert
	s.mu.Unlock()

	for _, blk := range blocks {
		if blk == nil {
			continue
		}
		localHeight := s.engine.Height()
		if localHeight == 0 || blk.Header.Height != localHeight {
			continue
		}
		if err := blk.ValidateBasic(); err != nil {
			log.Printf("[sync] invalid block header at h=%d: %v", blk.Header.Height, err)
			continue
		}

		// Resolve proposer public key from ValidatorSet (or single-key test fallback).
		pubKey := s.validatorPub
		if vs != nil {
			val := vs.Get(blk.Header.ValidatorAddr)
			if val == nil || val.VotingPower == 0 || len(val.PublicKey) != crypto.PublicKeySize {
				log.Printf("[sync] unknown or unkeyed validator %x at h=%d", blk.Header.ValidatorAddr[:4], blk.Header.Height)
				continue
			}
			pubKey = val.PublicKey
		}
		if len(pubKey) != crypto.PublicKeySize {
			log.Printf("[sync] missing validator pubkey for h=%d", blk.Header.Height)
			continue
		}
		if err := blk.VerifyValidatorSig(pubKey); err != nil {
			log.Printf("[sync] invalid block sig at h=%d: %v", blk.Header.Height, err)
			continue
		}
		// Enforce >2/3 BFT precommit quorum certificate whenever attached, and
		// unconditionally on multi-validator networks when requireCommitCert is active.
		if vs != nil && (len(blk.CommitVotes) > 0 || (requireCert && vs.Len() > 1)) {
			if err := consensus.VerifyCommitCertificate(vs, blk, s.effectiveChainID()); err != nil {
				log.Printf("[sync] invalid BFT commit cert at h=%d: %v", blk.Header.Height, err)
				continue
			}
		}

		// Parent linkage & timestamp monotonicity / drift check.
		prev := s.engine.BlockByHeight(localHeight - 1)
		if prev == nil || blk.Header.PrevHash != prev.Hash {
			log.Printf("[sync] prev-hash mismatch at h=%d", blk.Header.Height)
			continue
		}
		if blk.Header.Timestamp <= prev.Header.Timestamp {
			log.Printf("[sync] timestamp %d not strictly after parent %d at h=%d", blk.Header.Timestamp, prev.Header.Timestamp, blk.Header.Height)
			continue
		}
		if blk.Header.Timestamp > time.Now().Add(consensus.MaxFutureBlockDrift).UnixNano() {
			log.Printf("[sync] timestamp %d exceeds future drift at h=%d", blk.Header.Timestamp, blk.Header.Height)
			continue
		}

		// Verify transaction signatures, uniqueness, hashes, and Merkle root before execution.
		expectedChainID := s.effectiveChainID()
		txHashes := make([][crypto.HashSize]byte, len(blk.Txs))
		seenTx := make(map[[crypto.HashSize]byte]bool, len(blk.Txs))
		invalidTx := false
		for i, tx := range blk.Txs {
			if tx == nil {
				invalidTx = true
				break
			}
			if err := tx.ValidateForChain(expectedChainID); err != nil {
				log.Printf("[sync] invalid tx at h=%d idx=%d: %v", blk.Header.Height, i, err)
				invalidTx = true
				break
			}
			if seenTx[tx.Hash] {
				log.Printf("[sync] duplicate tx at h=%d idx=%d", blk.Header.Height, i)
				invalidTx = true
				break
			}
			seenTx[tx.Hash] = true
			txHashes[i] = tx.Hash
		}
		if invalidTx {
			continue
		}
		if core.ComputeMerkleRoot(txHashes) != blk.Header.MerkleRoot {
			log.Printf("[sync] merkle root mismatch at h=%d", blk.Header.Height)
			continue
		}

		var snap *state.DB
		var receipts []*storage.TxReceipt
		var txResults []*state.TxResult
		var totalGas, totalBurned, totalTip uint64
		var burnedFees, reward uint64

		if s.st != nil {
			snap = s.st.Snapshot()
			execBaseFee := prev.Header.BaseFee
			receipts = make([]*storage.TxReceipt, len(blk.Txs))
			txResults = make([]*state.TxResult, len(blk.Txs))
			execFailed := false

			for i, tx := range blk.Txs {
				res, err := state.ApplyTransactionWithBlockContext(snap, tx, core.BlockGasLimit-totalGas, s.execVM, execBaseFee, blk.Header.Height, blk.Header.Timestamp, false)
				if err != nil {
					log.Printf("[sync] ApplyTransaction h=%d idx=%d: %v", blk.Header.Height, i, err)
					execFailed = true
					break
				}
				txResults[i] = res
				totalGas += res.GasUsed
				totalBurned += res.BurnedFee
				totalTip += res.ValidatorTip
				errStr := ""
				if res.Error != nil {
					errStr = res.Error.Error()
				}
				receipts[i] = &storage.TxReceipt{
					TxHash:       tx.Hash,
					BlockHash:    blk.Hash,
					BlockHeight:  blk.Header.Height,
					TxIndex:      uint32(i), // #nosec G115 -- block tx count bounded
					GasUsed:      res.GasUsed,
					FeeCollected: res.FeeCollected,
					BurnedFee:    res.BurnedFee,
					ValidatorTip: res.ValidatorTip,
					Success:      res.Success,
					Error:        errStr,
					ReturnData:   res.ReturnData,
				}
			}
			if execFailed {
				continue
			}

			if totalGas != blk.Header.GasUsed {
				log.Printf("[sync] gas used mismatch at h=%d: header=%d computed=%d", blk.Header.Height, blk.Header.GasUsed, totalGas)
				continue
			}
			if totalBurned != blk.Header.BurnedFees {
				log.Printf("[sync] burned fees mismatch at h=%d: header=%d computed=%d", blk.Header.Height, blk.Header.BurnedFees, totalBurned)
				continue
			}
			expectedBaseFee := core.NextBaseFee(execBaseFee, totalGas)
			if blk.Header.BaseFee != expectedBaseFee {
				log.Printf("[sync] base fee mismatch at h=%d: header=%d expected=%d", blk.Header.Height, blk.Header.BaseFee, expectedBaseFee)
				continue
			}

			reward = core.BlockReward(blk.Header.Height)
			burnedFees = totalBurned
			income, carry := bits.Add64(totalTip, reward, 0)
			if carry != 0 {
				continue
			}
			if income > 0 {
				valAcc := snap.GetAccount(blk.Header.ValidatorAddr)
				newBal, c2 := bits.Add64(valAcc.Balance, income, 0)
				if c2 != 0 {
					continue
				}
				valAcc.Balance = newBal
				snap.SetAccount(blk.Header.ValidatorAddr, valAcc)
			}

			// Verify & apply deterministic equivocation evidence if present.
			if err := verifyAndSlashSyncedEvidence(snap, vs, blk.Evidence, blk.Header.Height); err != nil {
				log.Printf("[sync] invalid equivocation evidence at h=%d: %v", blk.Header.Height, err)
				continue
			}

			// Mandatory non-skippable state root verification (ZeroHash NEVER bypasses).
			computedRoot := snap.PreviewRoot()
			if computedRoot != blk.Header.StateRoot {
				log.Printf("[sync] state root mismatch at h=%d: header=%s computed=%s",
					blk.Header.Height, crypto.ToHex(blk.Header.StateRoot), crypto.ToHex(computedRoot))
				continue
			}

			// Persist block and receipts first, then commit state atomically (rolling back on disk error).
			if s.store != nil {
				if err := s.store.PutBlockWithReceipts(blk, receipts); err != nil {
					log.Printf("[sync] store block h=%d: %v", blk.Header.Height, err)
					continue
				}
			}
			rollbackSnap := s.st.Snapshot()
			s.st.Apply(snap)
			if stateStore != nil {
				if err := stateStore.SaveState(s.st); err != nil {
					s.st.Apply(rollbackSnap)
					log.Printf("[sync] stateStore.SaveState h=%d: %v", blk.Header.Height, err)
					continue
				}
			} else if _, err := s.st.CommitAndFlush(); err != nil {
				s.st.Apply(rollbackSnap)
				log.Printf("[sync] failed to flush state db h=%d: %v", blk.Header.Height, err)
				continue
			}
			if s.store != nil {
				if err := s.store.UpdateTip(blk.Header.Height, blk.Hash); err != nil {
					s.st.Apply(rollbackSnap)
					log.Printf("[sync] update tip h=%d: %v", blk.Header.Height, err)
					continue
				}
			}
		} else if s.store != nil {
			if err := s.store.PutBlockWithReceipts(blk, receipts); err != nil {
				log.Printf("[sync] store block h=%d: %v", blk.Header.Height, err)
				continue
			}
			if err := s.store.UpdateTip(blk.Header.Height, blk.Hash); err != nil {
				log.Printf("[sync] update tip h=%d: %v", blk.Header.Height, err)
				continue
			}
		}

		// Apply exact-once validator set slash, update delegations/epochs, and persist consensus state.
		if vs != nil {
			for _, ev := range blk.Evidence {
				vs.SlashOnce(consensus.EvidenceKey(ev), ev.Voter, 1)
			}
		}
		if dm != nil {
			dm.ApplyCommittedBlock(blk, txResults, consensus.DefaultEpochBlocks)
		}
		if stateStore != nil && (vs != nil || dm != nil) {
			if rawSnap, err := consensus.MarshalConsensusSnapshot(vs, dm); err != nil {
				log.Printf("[sync] marshal consensus snapshot h=%d: %v", blk.Header.Height, err)
			} else if err := stateStore.SaveConsensusSnapshot(rawSnap); err != nil {
				log.Printf("[sync] save consensus snapshot h=%d: %v", blk.Header.Height, err)
			}
		}

		if pool != nil {
			pool.PurgeCommitted(blk.Txs)
		}
		if s.engine != nil {
			s.engine.InjectBlock(blk)
		}
		if onBlockApplied != nil {
			onBlockApplied(blk)
		}
		log.Printf("[sync] applied block h=%d hash=%s txs=%d burned=%d reward=%d",
			blk.Header.Height, crypto.ToHex(blk.Hash)[:12]+"…", len(blk.Txs), burnedFees, reward)
	}
}

func verifyAndSlashSyncedEvidence(st *state.DB, vs *consensus.ValidatorSet, evidence []core.EquivocationEvidence, height uint64) error {
	if len(evidence) == 0 {
		return nil
	}
	seen := make(map[[crypto.AddressSize]byte]bool, len(evidence))
	for _, ev := range evidence {
		if ev.HashA == ev.HashB || ev.Height == 0 || ev.Height > height {
			return errBadSyncedEvidence
		}
		if vs != nil && !vs.Contains(ev.Voter) {
			return errBadSyncedEvidence
		}
		vA := &consensus.Vote{Type: ev.VoteType, Height: ev.Height, Round: ev.Round, BlockHash: ev.HashA, Voter: ev.Voter, PublicKey: ev.PublicKey, Signature: ev.SigA}
		vB := &consensus.Vote{Type: ev.VoteType, Height: ev.Height, Round: ev.Round, BlockHash: ev.HashB, Voter: ev.Voter, PublicKey: ev.PublicKey, Signature: ev.SigB}
		if err := vA.Verify(); err != nil {
			return err
		}
		if err := vB.Verify(); err != nil {
			return err
		}
		if !seen[ev.Voter] {
			seen[ev.Voter] = true
			acc := st.GetAccount(ev.Voter)
			if acc != nil && acc.Balance > 0 {
				acc.Balance -= acc.Balance / 10
				st.SetAccount(ev.Voter, acc)
			}
		}
	}
	return nil
}

var errBadSyncedEvidence = &syncErr{msg: "invalid equivocation evidence"}

type syncErr struct{ msg string }

func (e *syncErr) Error() string { return e.msg }
