# ONX Chain (`oenexa-node`) — Benchmark Report (Policy Section 21)

- **Generated (UTC):** `2026-12-14T00:45:36Z`
- **Total Suite Duration:** `1.87s`
- **Hardware Configuration:** `windows/amd64`, `20` logical CPUs, CPU `Intel64 Family 6 Model 154 Stepping 3, GenuineIntel`, `go1.27.5`
- **Validator Count:** `4` ML-DSA-65 BFT validators (`1` VotingPower each) + `1` observer
- **Network Conditions:** `127.0.0.1 loopback (libp2p Noise+Yamux+GossipSub, updated 2x workload 5x50 txs, 0ms added RTT)`
- **Transaction Workload:** `5` blocks x `50` signed ML-DSA-65 transfers (`250` total txs); `101` accounts in state snapshot

## 1. Measured Results

| Domain | Metric | Observed Value | Details |
|:---|:---|:---|:---|
| Execution | Sequential `ApplyBlock` TPS | **654754.98 tx/s** | 0.38 ms for 250 signed txs |
| Execution | Parallel `ApplyBlockParallel` TPS | **346170.20 tx/s** | 0.72 ms (0.53x vs sequential) |
| Cluster BFT | End-to-End Multi-Node Pipeline TPS | **1102.39 tx/s** | 4 validators, 5 blocks, LevelDB persistence |
| Latency | Transaction Finality Latency | **45.36 ms** avg | p50=45.38 ms, p95=47.45 ms, max=48.30 ms |
| Latency | BFT Block Finality Latency | **40.29 ms** avg | p50=41.06 ms, p95=41.55 ms, max=43.64 ms |
| Propagation | P2P Block Dissemination (GossipSub) | **14.60 ms** avg | p95=16.60 ms, max=17.15 ms (15 peer samples) |
| Consensus | BFT + ML-DSA-65 + Disk Overhead | **99.95%** | Finality=40.29 ms vs Pure Exec=0.020 ms/block (+40.27 ms) |
| Network | Cluster Wire Bandwidth | **39.01 MB/s** | avg blk=276597 B, tx=5662 B, vote=7334 B |
| CPU / Memory | Cluster Process Utilization | **13.78% CPU** | 625.00 ms CPU, heap delta=50.52 MiB, total alloc=202.72 MiB |
| State Sync | Block-by-Block `/oenexa/sync/1.0.0` | **62.26 ms** | 80.31 blocks/s across 5 blocks |
| State Sync | Snapshot `/oenexa/snapshot/1.0.0` | **10.06 ms** | 10042.96 accts/s (101 accounts, 416408 B bundle, 6.19x speedup) |
| Storage | LevelDB Disk Throughput & Growth | **80.92 MB/s** | Archive=1871677 B (374335 B/blk) -> Pruned=1000451 B (46.55% saved) |
| Startup | Cold LevelDB + Integrity Recovery | **31.52 ms** | Open + LoadState + VerifyChainIntegrity |

## 2. Feature Comparison (Baseline Mode vs. Optimized / Updated Mode)

| Mechanism | Baseline Result | Updated / Optimized Result | Measured Impact |
|:---|:---|:---|:---|
| Execution Engine | Sequential: `654754.98 tx/s` (`0.38 ms`) | Parallel: `346170.20 tx/s` (`0.72 ms`) | **0.53x throughput** |
| State Synchronization | Block-by-Block: `62.26 ms` | Verifiable Snapshot: `10.06 ms` | **6.19x faster catch-up** |
| LevelDB Storage Mode | Archive: `1871677 bytes` | Pruned + Compacted (`retain=2`): `1000451 bytes` | **46.55% smaller** |

## 3. Baseline vs. Updated Run Comparison

Comparing baseline captured `2026-12-14T00:45:33Z` (127.0.0.1 loopback (libp2p Noise+Yamux+GossipSub, baseline 5x25 txs, 0ms added RTT)) against updated run captured `2026-12-14T00:45:36Z` (127.0.0.1 loopback (libp2p Noise+Yamux+GossipSub, updated 2x workload 5x50 txs, 0ms added RTT)):

| Category | Metric | Baseline | Updated | Delta |
|:---|:---|---:|---:|---:|
| Execution | Sequential State TPS (tx/s) | 643945.11 | 654754.98 | +1.68% |
| Execution | Parallel State TPS (tx/s) | 270058.27 | 346170.20 | +28.18% |
| Cluster BFT | Multi-Validator Pipeline TPS (tx/s) | 747.38 | 1102.39 | +47.50% |
| Cluster BFT | Tx Finality Latency (Avg) (ms) | 33.15 | 45.36 | +36.83% |
| Cluster BFT | Block Finality Latency (Avg) (ms) | 30.85 | 40.29 | +30.60% |
| Cluster BFT | P2P Block Propagation (Avg) (ms) | 9.52 | 14.60 | +53.36% |
| Cluster BFT | Consensus Overhead Share (%) | 99.96 | 99.95 | -0.01% |
| Resources | Cluster CPU Utilization (%) | 18.22 | 13.78 | -24.37% |
| Resources | Cluster Heap Delta (MiB) | 46.48 | 50.52 | +8.69% |
| Network | Cluster P2P Bandwidth (MB/s) | 29.14 | 39.01 | +33.87% |
| Sync | Block-by-Block Sync Duration (ms) | 40.41 | 62.26 | +54.07% |
| Sync | Verified Snapshot Sync Duration (ms) | 10.20 | 10.06 | -1.37% |
| Storage | LevelDB Disk Write Throughput (MB/s) | 61.20 | 80.92 | +32.22% |
| Storage | Archive Footprint (bytes) | 1024624.00 | 1871677.00 | +82.67% |
| Storage | Pruned+Compacted Footprint (bytes) | 584249.00 | 1000451.00 | +71.24% |
| Storage | Cold Node Startup Recovery (ms) | 50.00 | 31.52 | -36.96% |


## 4. Reproducible Go Package Benchmarks (`go test -bench`)

Executed with `-benchtime=50ms -benchmem`:

```text
goos: windows
goarch: amd64
pkg: github.com/oenexa/oenexa/internal/core
cpu: 12th Gen Intel(R) Core(TM) i9-12900H
BenchmarkTransactionComputeHash-20    	   12040	      7754 ns/op	    2304 B/op	       1 allocs/op
PASS
ok  	github.com/oenexa/oenexa/internal/core	1.210s
goos: windows
goarch: amd64
pkg: github.com/oenexa/oenexa/internal/crypto
cpu: 12th Gen Intel(R) Core(TM) i9-12900H
BenchmarkMLDSASign-20      	     559	    150296 ns/op	   77634 B/op	       5 allocs/op
BenchmarkMLDSAVerify-20    	     810	     75457 ns/op	   41410 B/op	       5 allocs/op
PASS
ok  	github.com/oenexa/oenexa/internal/crypto	1.252s
goos: windows
goarch: amd64
pkg: github.com/oenexa/oenexa/internal/mempool
cpu: 12th Gen Intel(R) Core(TM) i9-12900H
BenchmarkMempoolAdd-20               	  276867	       181.3 ns/op	     256 B/op	       2 allocs/op
BenchmarkMempoolPurgeCommitted-20    	   19862	      2977 ns/op	       0 B/op	       0 allocs/op
PASS
ok  	github.com/oenexa/oenexa/internal/mempool	11.570s
goos: windows
goarch: amd64
pkg: github.com/oenexa/oenexa/internal/mpt
cpu: 12th Gen Intel(R) Core(TM) i9-12900H
BenchmarkMPTUpdate-20            	    4291	     19874 ns/op	    9501 B/op	      64 allocs/op
BenchmarkMPTCommitRoot_10k-20    	       1	 327833900 ns/op	312852104 B/op	 1924070 allocs/op
BenchmarkMPTGet-20               	   13968	      3970 ns/op	    5280 B/op	      99 allocs/op
BenchmarkMPTProve-20             	   25107	      2258 ns/op	    9248 B/op	      34 allocs/op
BenchmarkVerifyProof-20          	   62942	      1120 ns/op	       0 B/op	       0 allocs/op
BenchmarkEncodeAccountHash-20    	  204756	       292.6 ns/op	       0 B/op	       0 allocs/op
PASS
ok  	github.com/oenexa/oenexa/internal/mpt	3.115s
goos: windows
goarch: amd64
pkg: github.com/oenexa/oenexa/internal/state
cpu: 12th Gen Intel(R) Core(TM) i9-12900H
BenchmarkStateDBSetGet-20                   	  575152	       144.3 ns/op	     160 B/op	       2 allocs/op
BenchmarkStateDBCommitRoot_10k-20           	       1	 154408900 ns/op	142318504 B/op	  857798 allocs/op
BenchmarkApplyBlockSequential-20            	      10	   5350660 ns/op	 9476955 B/op	  100157 allocs/op
BenchmarkApplyBlockParallel-20              	       4	  13239025 ns/op	11193820 B/op	  100295 allocs/op
BenchmarkTPS_ApplyBlock_500Tx-20            	      85	    716962 ns/op	    697387 tx/s	 1517979 B/op	   20025 allocs/op
BenchmarkTPS_ApplyBlockParallel_500Tx-20    	      42	   1410536 ns/op	    354475 tx/s	 1619859 B/op	   20020 allocs/op
PASS
ok  	github.com/oenexa/oenexa/internal/state	2.780s
goos: windows
goarch: amd64
pkg: github.com/oenexa/oenexa/internal/consensus
cpu: 12th Gen Intel(R) Core(TM) i9-12900H
BenchmarkBFT_ConsensusFinality_4Validators-20    	       3	  16898933 ns/op	        17.05 ms/finality	      1466 tx/s	 6757040 B/op	    3290 allocs/op
BenchmarkBFT_VoteSignAndVerify-20                	     270	    231210 ns/op	  119429 B/op	      14 allocs/op
PASS
ok  	github.com/oenexa/oenexa/internal/consensus	1.059s
goos: windows
goarch: amd64
pkg: github.com/oenexa/oenexa/internal/storage
cpu: 12th Gen Intel(R) Core(TM) i9-12900H
BenchmarkStorage_ArchiveWriteAndStartup-20    	       1	 140045300 ns/op	        69.29 ms/startup	33748032 B/op	    9338 allocs/op
BenchmarkStorage_SnapshotExportVerify-20      	      61	    996605 ns/op	    100341 accounts/s	  975636 B/op	    6953 allocs/op
BenchmarkStateStoreSave1kAccounts-20          	       3	  17596967 ns/op	11068336 B/op	   51180 allocs/op
PASS
ok  	github.com/oenexa/oenexa/internal/storage	1.178s
goos: windows
goarch: amd64
pkg: github.com/oenexa/oenexa/test
cpu: 12th Gen Intel(R) Core(TM) i9-12900H
BenchmarkCluster_MultiNodePolicySuite-20    	       1	1361697000 ns/op	       516.0 cluster-tx/s	        27.60 ms/finality	         6.880 ms/prop	         5.340 ms/snap-sync	        55.96 ms/startup	316852336 B/op	 1809080 allocs/op
PASS
ok  	github.com/oenexa/oenexa/test	1.523s
```

## 5. Post-Hardening Verification Benchmarks (`2026-12-27`, `feat/mainnet-production-readiness`)

Re-measured after adding `OENEXA_VOTE_V1 || ChainID` BFT vote domain separation, `>2/3` `CommitVotes` certificate generation/verification, `ONXTX01` canonical binary codec, and strict snapshot state replacement:

- **Hardware / Runtime:** `windows/amd64`, `12th Gen Intel(R) Core(TM) i9-12900H` (20 logical CPUs), `go1.27.5`, `GOWORK=off`, `CGO_ENABLED=0`
- **Command:** `go test -mod=readonly -run='^$' -bench='BenchmarkTransactionComputeHash|BenchmarkMLDSA|BenchmarkTPS_ApplyBlock|BenchmarkBFT_|BenchmarkStorage_SnapshotExportVerify' -benchtime=50ms -benchmem ./internal/core ./internal/crypto ./internal/state ./internal/consensus ./internal/storage`
- **Limitations:** Single-host loopback / in-process microbenchmarks (`0ms` WAN RTT); real-world multi-region WAN finality latency scales with inter-validator RTT plus ML-DSA-65 wire payload size (`~5.6 KB/tx`, `~7.3 KB/vote`).

| Package / Benchmark | Throughput / Latency | Allocs / Memory |
|:---|:---|:---|
| `core/BenchmarkTransactionComputeHash` | `5,739 ns/op` | `2,304 B/op`, `1 allocs/op` |
| `crypto/BenchmarkMLDSASign` | `575,642 ns/op` (`0.58 ms`) | `77,634 B/op`, `5 allocs/op` |
| `crypto/BenchmarkMLDSAVerify` | `80,632 ns/op` (`80.6 µs`) | `41,417 B/op`, `5 allocs/op` |
| `state/BenchmarkTPS_ApplyBlock_500Tx` | `569,593 tx/s` (`0.88 ms / 500 tx`) | `1,525,180 B/op`, `19,860 allocs/op` |
| `state/BenchmarkTPS_ApplyBlockParallel_500Tx` | `345,853 tx/s` (`1.45 ms / 500 tx`) | `1,636,750 B/op`, `19,998 allocs/op` |
| `consensus/BenchmarkBFT_ConsensusFinality_4Validators` | `17.29 ms/finality`, `1,446 tx/s` | `6,828,733 B/op`, `3,284 allocs/op` |
| `consensus/BenchmarkBFT_VoteSignAndVerify` | `384,610 ns/op` | `119,269 B/op`, `12 allocs/op` |
| `storage/BenchmarkStorage_SnapshotExportVerify` | `88,596 accounts/s` (`1.13 ms/op`) | `974,140 B/op`, `6,924 allocs/op` |

