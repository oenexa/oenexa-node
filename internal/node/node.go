// Package node wires every OENEXA subsystem together into a production-ready
// full node.
//
// Lifecycle:
//
//  1. Load configuration (TOML file or defaults).
//  2. Open LevelDB databases (block store and state store).
//  3. Load or initialize the blockchain from the genesis configuration.
//  4. Start the P2P network node and dial bootstrap peers.
//  5. Start the consensus engine (block production, if miner_enabled).
//  6. Start the chain syncer (catch-up from peers).
//  7. Start the JSON-RPC server (if rpc.enabled).
//  8. Start the Prometheus metrics server (if metrics.enabled).
//  9. Start the upgrade manager.
//
// 10. Block until context cancellation, then shut down cleanly.
package node

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/genesis"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/metrics"
	"github.com/oenexa/oenexa/internal/p2p"
	"github.com/oenexa/oenexa/internal/rpc"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
	chainsync "github.com/oenexa/oenexa/internal/sync"
	"github.com/oenexa/oenexa/internal/upgrade"
	"github.com/oenexa/oenexa/internal/vm"
)

// Node is a fully wired OENEXA full node.
type Node struct {
	approval        *genesis.Approval
	cfg             *config.Config
	wallet          *crypto.Wallet
	st              *state.DB
	pool            *mempool.Mempool
	blockStore      *storage.BlockStore
	stateStore      *storage.StateStore
	blockDB         *storage.DB
	stateDB         *storage.DB
	p2pNode         *p2p.Node
	engine          *consensus.Engine
	delegationMgr   *consensus.DelegationManager
	execVM          *vm.VM
	syncer          *chainsync.Syncer
	rpcServer       *rpc.Server
	upgradeMgr      *upgrade.Manager
	wg              sync.WaitGroup
	shutdownOnce    sync.Once
	closeStoresOnce sync.Once
}

// ConfigureLogging initializes Go's structured JSON logger (slog) at level
// ("debug", "info", "warn", or "error") writing to os.Stderr.
func ConfigureLogging(level string) error {
	return ConfigureLoggingWithWriter(level, os.Stderr)
}

// ConfigureLoggingWithWriter initializes slog JSON logging to w at the given level.
func ConfigureLoggingWithWriter(level string, w io.Writer) error {
	if w == nil {
		w = os.Stderr
	}
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		lvl = slog.LevelInfo
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return fmt.Errorf("unknown log level %q (want debug, info, warn, or error)", level)
	}
	logger := slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lvl}))
	slog.SetDefault(logger)
	return nil
}

// New constructs a full node from the given config and keystore password.
//
// If keystorePassword is empty, a fresh ephemeral wallet is generated and
// not persisted (useful for devnet / CI runs).
func New(cfg *config.Config, keystorePassword string) (*Node, error) {
	n := &Node{cfg: cfg}
	if err := n.prepareGenesis(); err != nil {
		slog.Error("genesis_rejected", "stage", "manifest")
		return nil, err
	}

	if err := n.initWallet(keystorePassword); err != nil {
		return nil, err
	}
	if err := n.checkSigner(); err != nil {
		n.wallet.Zeroize()
		slog.Error("genesis_rejected", "stage", "signer")
		return nil, err
	}
	if err := n.initStorage(); err != nil {
		n.shutdown()
		return nil, err
	}

	chain, initialValidators, err := n.initStateAndChain()
	if err != nil {
		n.shutdown()
		return nil, err
	}
	if err := n.initZK(); err != nil {
		n.shutdown()
		return nil, err
	}

	n.pool = mempool.New(0)
	// Use a background context for VM initialization since it outlives individual requests.
	execVM, err := vm.NewVM(context.Background())
	if err != nil {
		n.shutdown()
		return nil, fmt.Errorf("init wasm vm: %w", err)
	}
	n.execVM = execVM

	vs, validators, err := n.buildValidatorSet(initialValidators)
	if err != nil {
		n.shutdown()
		return nil, err
	}
	if err := n.initUpgrade(validators); err != nil {
		n.shutdown()
		return nil, err
	}

	chainID := chainIDOrDefault(uint64(cfg.Chain.NetworkID))
	if err := n.initConsensus(chain, vs, chainID); err != nil {
		n.shutdown()
		return nil, err
	}

	n.initP2PAndSync(vs, chainID)
	n.initRPC(chainID)
	return n, nil
}

// Start launches all background goroutines and blocks until ctx is canceled.
func (n *Node) Start(ctx context.Context) {
	log.Printf("[node] OENEXA %s starting…", upgrade.Current())

	spawn := func(fn func()) {
		n.wg.Add(1)
		go func() {
			defer n.wg.Done()
			fn()
		}()
	}

	spawn(func() { n.upgradeMgr.Run(ctx) })

	if n.p2pNode != nil {
		if err := n.p2pNode.Start(ctx); err != nil {
			log.Printf("[p2p] start failed: %v", err)
		} else if len(n.cfg.P2P.BootstrapPeers) > 0 {
			spawn(func() { n.bootstrapLoop(ctx) })
		}
	}

	if n.syncer != nil {
		spawn(func() { n.syncer.Run(ctx) })
	}
	if n.cfg.Node.MinerEnabled {
		spawn(func() { n.engine.Run(ctx) })
	}

	spawn(func() { n.blockLoop(ctx) })
	spawn(func() { n.telemetryLoop(ctx) })

	if n.rpcServer != nil {
		n.rpcServer.Start(ctx)
	}
	if n.cfg.Metrics.Enabled {
		addr := n.cfg.Metrics.ListenAddr
		spawn(func() { metrics.Serve(ctx, addr) })
	}

	log.Printf("[node] all subsystems running (miner=%v, rpc=%v, metrics=%v)",
		n.cfg.Node.MinerEnabled, n.cfg.RPC.Enabled, n.cfg.Metrics.Enabled)

	<-ctx.Done()
	log.Println("[node] shutting down…")
	n.shutdown()
}

// blockLoop receives committed blocks, persists them, broadcasts them, and updates metrics.
func (n *Node) blockLoop(ctx context.Context) {
	lastCommit := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case blk := <-n.engine.CommitCh():
			now := time.Now()
			metrics.BlockProductionDuration.Observe(now.Sub(lastCommit).Seconds())
			lastCommit = now
			h := blk.Header.Height
			reward := core.BlockReward(h)
			supply := core.CirculatingSupply(h)

			log.Printf("[node] ✓ block h=%d hash=%s txs=%d gasUsed=%d baseFee=%d burned=%d nano-ONXC reward=%d ONXC supply=%d ONXC",
				h,
				crypto.ToHex(blk.Hash)[:12]+"…",
				len(blk.Txs),
				blk.Header.GasUsed,
				blk.Header.BaseFee,
				blk.Header.BurnedFees,
				reward/core.OneONXC,
				supply/core.OneONXC,
			)

			// Persist fallback (OnBlockCommitted normally persists synchronously with receipts & tip order).
			if n.engine.OnBlockCommitted == nil {
				if n.blockStore != nil {
					_ = n.blockStore.PutBlock(blk)
				}
				if n.stateStore != nil {
					_ = n.stateStore.SaveState(n.st)
				}
				if n.blockStore != nil {
					_ = n.blockStore.UpdateTip(h, blk.Hash)
				}
			}

			if n.p2pNode != nil {
				bCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				_ = n.p2pNode.BroadcastBlock(bCtx, blk)
				cancel()
			}

			metrics.ChainHeight.Set(float64(h))
			if n.wallet != nil && blk.Header.ValidatorAddr == n.wallet.Address {
				metrics.BlocksProduced.Inc()
			}
			metrics.TxProcessed.Add(float64(len(blk.Txs)))
			metrics.FeeBurned.Add(float64(blk.Header.BurnedFees))
			metrics.BaseFee.Set(float64(blk.Header.BaseFee))
			metrics.ConsensusRound.Set(float64(n.engine.Round()))
			metrics.LatestBlockTimestamp.Set(float64(blk.Header.Timestamp) / 1e9)
			if n.p2pNode != nil {
				metrics.PeerCount.Set(float64(n.p2pNode.PeerCount()))
			}
			metrics.MempoolSize.Set(float64(n.pool.Len()))
			if n.rpcServer != nil {
				n.rpcServer.PublishBlock(blk)
			}

			if h > 0 && h%100 == 0 && strings.EqualFold(n.cfg.Storage.PruningMode, "pruned") && n.blockStore != nil {
				if pruned, pErr := n.blockStore.PruneOldBlocks(n.cfg.Storage.RetainBlocks); pErr != nil {
					log.Printf("[storage] background block prune h=%d error: %v", h, pErr)
				} else if pruned > 0 {
					log.Printf("[storage] pruned %d historical blocks below retain window (%d)", pruned, n.cfg.Storage.RetainBlocks)
				}
			}
		}
	}
}

func (n *Node) closeNetworkAndRPC(timeout time.Duration) {
	shutCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if n.rpcServer != nil {
		_ = n.rpcServer.Shutdown(shutCtx)
	}
	if n.p2pNode != nil {
		_ = n.p2pNode.Close()
	}
}

func (n *Node) closeStores() {
	n.closeStoresOnce.Do(func() {
		if n.execVM != nil {
			n.execVM.Close(context.Background())
		}
		if n.blockDB != nil {
			_ = n.blockDB.Close()
		}
		if n.stateDB != nil {
			_ = n.stateDB.Close()
		}
	})
}

// closeForUpgrade releases network sockets and LevelDB locks before binary re-exec
// without waiting on n.wg (avoiding self-deadlock inside upgradeMgr.Run).
func (n *Node) closeForUpgrade() {
	n.closeNetworkAndRPC(3 * time.Second)
	n.closeStores()
}

// shutdown releases all resources after stopping HTTP servers and waiting for
// background subsystems to finish cleanly. Safe to call multiple times.
func (n *Node) shutdown() {
	n.shutdownOnce.Do(func() {
		n.closeNetworkAndRPC(5 * time.Second)

		wgDone := make(chan struct{})
		go func() {
			n.wg.Wait()
			close(wgDone)
		}()
		select {
		case <-wgDone:
		case <-time.After(5 * time.Second):
			log.Println("[node] timed out waiting for background subsystems before closing databases")
		}

		n.closeStores()
		if n.wallet != nil {
			n.wallet.Zeroize()
		}
		log.Println("[node] shutdown complete")
	})
}

// StatusReport returns a human-readable one-line status summary.
func (n *Node) StatusReport() string {
	height := n.engine.Height()
	peers := 0
	if n.p2pNode != nil {
		peers = n.p2pNode.PeerCount()
	}
	return fmt.Sprintf("height=%d peers=%d mempool=%d", height, peers, n.pool.Len())
}
