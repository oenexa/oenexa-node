# OENEXA Node Remediation — Phases 7.6–7.9 (ChainID Discovery, WS/SSE Streaming, Signed Releases & Chaos)

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

## 14. Phase 7.6 Detailed Implementation Notes — Multi-Network `ChainID` & `oenexa-cli` Parity (`cmd/node`, `cmd/oenexa-cli`, `cmd/loadtest`)

- **Dynamic Non-Mainnet `ChainID` Resolution (`cmd/node/{tx_query_cmd.go, wallet_cmd.go}`, `cmd/oenexa-cli/transfer_rpc.go`, `cmd/loadtest/main.go`):**
  - Replaced hardcoded mainnet `core.ChainID` (`1`) in `oenexa-node tx send`, legacy `wallet {shield,unshield}`, `oenexa-cli transfer`, and `loadtest` with `onxc_chainInfo` discovery (`resolveActiveChainID`, `resolveChainID`, `fetchChainID`) and `--chain-id` override on `oenexa-cli transfer`, enabling seamless testnet (`2`) and devnet (`1337`) signing while falling back cleanly to `core.ChainID`.
- **`oenexa-cli` Quantum/ZK Security & Witness Inspection (`cmd/oenexa-cli/main.go`):**
  - Added `oenexa-cli security` (`onxc_getQuantumSecurityReport`) and `oenexa-cli witness <idx|cmHex>` (`onxc_getShieldedWitness`), and updated `oenexa-cli info` labels to Category-A `ONX Chain` terminology.
- **Verification:** Covered by `TestPhase7_CLITxSendDynamicChainID` (`cmd/node/remediation_phase7_test.go`), `TestCLI_DynamicChainIDSecurityAndWitness` (`cmd/oenexa-cli/cli_test.go`), and `TestFetchChainID_DevnetAndFallback` (`cmd/loadtest/loadtest_test.go`).

---

## 15. Phase 7.7 Detailed Implementation Notes — Real-Time WebSocket & SSE Block Streaming (`internal/rpc`, `internal/sync`, `internal/node`)

- **Bounded Non-Blocking Event Broker & Dual Stream Endpoints (`internal/rpc/stream.go`, `internal/rpc/server.go`):**
  - Added bounded subscriber management (`maxStreamSubscribers = 128`, non-blocking `32`-slot channels) so slow/stalled clients drop frames safely without blocking consensus commits.
  - Added `GET /api/events` (`text/event-stream` SSE with `http.NewResponseController` deadline clearing and `15s` keepalive heartbeats) and `GET /ws` (RFC 6455 WebSocket via `gorilla/websocket` supporting both native `newHead` frames and `eth_subscribe` / `onxc_subscribe` `["newHeads"]`), enforcing Bearer auth and origin allowlist validation (`checkWSOrigin`) against CSWSH.
  - Wired `Server.PublishBlock` from both `Node.blockLoop` (`internal/node/node.go`) and `Syncer.ApplyBlocks` (`internal/sync/{syncer.go, sync_apply.go}`, `internal/node/init_network.go`), and documented `/api/events` and `/ws` in `api/v1/openapi.json` and `docs/API.md`.
- **Verification:** Covered by `TestRPC_SSEStreamReceivesInitialAndPublishedBlocks`, `TestRPC_WebSocketNewHeadsAndETHSubscribeFlow`, and `TestRPC_StreamSecurityOriginAndBearerAuth` (`internal/rpc/stream_test.go`).

---

## 16. Phase 7.8 Detailed Implementation Notes — Reproducible Signed Release Pipeline (`internal/upgrade`, `cmd/node`, `scripts/build-release.sh`, `.github/workflows/release.yml`)

- **Upgrade Asset & Checksum Parity (`internal/upgrade/{release.go, downloader.go, manager.go, release_ops.go}`):**
  - Extended `Release` with optional explicit `SignatureURL`, aligned `selectReleaseAssets` to prefer canonical `node-<os>-<arch>` while supporting branded `oenexa-node-<os>-<arch>` aliases, and updated `normalizeChecksum` to accept both bare `<hex>` and multi-column `SHA3SUMS` lines.
  - Added `WriteChecksumFile`, `VerifyFileChecksum`, `SignReleaseAsset`, `VerifyReleaseAsset`, and `ParseReleasePubKeys` enforcing constant-time SHA-3-256 verification and strict `3,309`-byte ML-DSA-65 detached signature checks.
- **Maintainer & Operator CLI (`cmd/node/{release_cmd.go, main.go}`):**
  - Added `oenexa-node release {checksum,sign,verify,pubkey}` using encrypted Argon2id + AES-256-GCM maintainer keystores (zeroizing decrypted secrets immediately via `defer w.Zeroize()`) and fallback loading of `[upgrade].trusted_release_pubkeys` from `--config`.
- **Reproducible Cross-Platform Build & Tag Release CI/CD (`scripts/build-release.sh`, `Makefile`, `.github/workflows/release.yml`):**
  - Cross-compiles deterministic static (`CGO_ENABLED=0 -trimpath -ldflags="-s -w -buildid="`) binaries for `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, and `windows/amd64`, verifies `linux/amd64` bit-for-bit SHA-3-256 reproducibility, writes `.sha3sum` + `SHA3SUMS`, optionally signs/verifies via ML-DSA-65 maintainer keystore, and publishes release bundles + build provenance on `v*` tag pushes.
- **Verification:** Covered by `internal/upgrade/release_ops_test.go`, `cmd/node/release_cmd_test.go`, `go vet`, `<385`-line compliance checks, and live `scripts/build-release.sh` reproducible signing dry-run.

---

## 17. Phase 7.9 Detailed Implementation Notes — Multi-Region Chaos, Partition Healing & Soak Resilience (`internal/consensus`, `internal/p2p`, `internal/storage`, `test/`)

- **BFT Partition Healing, View-Change Re-Proposal & Timing Safety (`internal/consensus/{validator.go, engine.go, engine_commit.go, engine_proposal.go, engine_votes.go}`):**
  - Added `ValidatorSet.HasOneThirdPlusPower` and `maybeSkipToHigherRoundLocked` inside `Engine.ProcessVote` so staggered partitions automatically synchronize onto the active highest round whenever `> 1/3` voting power (exceeding Byzantine threshold `f`) is observed, preserving Tendermint `lockedBlock`/`validBlock` safety locks.
  - Preserved `lastOwnProposal` and `heightProposals` across view-change timeouts within an uncommitted height so validators re-propose their existing HWM-signed block cleanly (`maybeAdoptCachedProposalLocked`) instead of colliding with `PersistentLocalSigner.ErrDuplicateBlockProposal`.
  - Added thread-safe per-engine `SetBlockTiming(interval, roundTimeout)` without mutating global variables under `-race`.
- **P2P Firewall, Honest Sync Cooldown & GossipSub Lifecycle Fix (`internal/p2p/{firewall.go, settings.go, node.go, gater.go, streams.go}`):**
  - Added `Node.BlockPeer`, `Node.UnblockPeer`, and `Node.IsPeerBlocked` integrated directly into `banGater`, updated `handleSyncStream` cooldown rejections to drop excess streams without 24-hour self-banning honest catching-up peers, and fixed GossipSub router goroutine leaks by wiring cancellable `psCtx` (`psCancel`) into `Node.Close()`.
- **Snapshot Fast-Sync Integrity Marker (`internal/storage/{pruning.go, snapshot_sync.go}`, `internal/sync/sync_snapshot.go`):**
  - Added `(BlockStore).SetPrunedBelow` and invoked it during `ApplyVerifiedStateSnapshot` / `ApplySnapshotBundle` so `VerifyChainIntegrity()` (`oenexa-node db verify`) succeeds cleanly on snapshot-fast-synced stores.
- **Chaos & Soak Campaigns (`test/{chaos_harness_test.go, chaos_partition_test.go, chaos_soak_resilience_test.go}`, `scripts/run-chaos-soak.sh`, `Makefile`):**
  - Verified `TestChaos_Symmetric2v2SplitBrainSafetyAndAutoHeal`, `TestChaos_Asymmetric3v1PartitionAndHeal`, and `TestChaos_MultiRegionJitterChurnAndSnapshotSoak` (cross-region jitter + 10% packet drop chaos + rolling validator crash/HWM recovery + `/oenexa/snapshot/1.0.0` observer fast-sync + exact ONXC supply conservation + goroutine leak checks).
