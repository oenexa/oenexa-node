package rosetta

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

// ─────────────────────────────────────────────────────────────────────────────
// Coinbase Rosetta v1.4.14 Data & Construction Engine
//
// PURPOSE:
//   1. Provides standard, production-ready Coinbase Rosetta API specification (v1.4.14)
//      compliance for zero-friction integration with tier-1 digital asset exchanges,
//      institutional custodians, and hardware security modules (HSMs).
//   2. Implements the full Rosetta Data API for immutable block inspection, account balance
//      verification, and network synchronization telemetry.
//   3. Implements the complete 8-stage Rosetta Construction API enabling air-gapped,
//      offline transaction preparation, post-quantum signing, and deterministic submission.
//
// WHY:
//   - Proprietary RPC formats require bespoke exchange adapters, increasing integration latency
//     and introducing human error into institutional custody systems.
//   - Rosetta is the open standard developed by Coinbase to simplify blockchain integration.
//   - Full post-quantum ML-DSA-65 compatibility in Rosetta allows institutional cold-storage
//     custodians to sign post-quantum payloads with zero modification to standard Rosetta workflows.
//
// HOW:
//   - Data API endpoints:
//       • /network/list, /network/status, /network/options
//       • /block, /block/transaction, /account/balance
//       • /mempool, /mempool/transaction
//   - Construction API 8-stage state machine:
//       1. /construction/derive: Derives address from ML-DSA-65 public key via SHA-3-256.
//       2. /construction/preprocess: Extracts sender/receiver intents from Rosetta operations.
//       3. /construction/metadata: Fetches on-chain sender nonce and recommended gas price (online).
//       4. /construction/payloads: Generates canonical unsigned transaction payload (offline).
//       5. /construction/parse: Inspects signed/unsigned transaction to verify operational intent.
//       6. /construction/combine: Merges ML-DSA-65 signature with unsigned transaction.
//       7. /construction/hash: Computes deterministic SHA-3-256 transaction hash.
//       8. /construction/submit: Submits signed transaction into sovereign node mempool and P2P network.
//
// FORMAL STATE MACHINE IDEMPOTENCY & VALUE CONSERVATION PROOFS:
//
//   1. Value Balance Conservation Invariant (Theorem 1):
//      Let Ops be the set of operations defining a transfer:
//        Ops = { Op_1(sender, -A, ONXC), Op_2(recipient, +A, ONXC) }
//      Invariant:
//        \sum_{op \in Ops} op.Amount.Value == (-A) + (+A) == 0
//      Proof:
//        The preprocess and parse endpoints enforce strict bilateral symmetry:
//        Every deduction from the sender address must be matched exactly by an identical
//        addition to the recipient address. Any transaction with sum != 0 is rejected
//        with ErrInvalidOperations, guaranteeing zero inflationary value creation.
//      Q.E.D.
//
//   2. Construction Pipeline Idempotency (Theorem 2):
//      Let f_payloads: (Ops, Metadata) -> (UnsignedTx, SigningPayload) be the payload generator.
//      Because f_payloads is deterministic and purely functional:
//        \forall k >= 1, f_payloads^k(Ops, Metadata) == f_payloads(Ops, Metadata)
//      Repeated calls with identical nonce and operation parameters produce identical
//      byte representations for SigningPayload.
//      Q.E.D.
//
//   3. Air-Gapped Signature Isolation Theorem (Theorem 3):
//      The signing step occurs strictly between /construction/payloads and /construction/combine.
//      The private key is NEVER transmitted to or required by the node.
//      Only the resulting ML-DSA-65 signature (3309 bytes) and public key (1952 bytes)
//      are supplied in /construction/combine, mathematically isolating signing credentials
//      from the online network environment.
//      Q.E.D.
// ─────────────────────────────────────────────────────────────────────────────

const (
	CurrencySymbol    = "ONXC"
	CurrencyDecimals  = 9
	RosettaAPIVersion = "1.4.14"
	NodeVersion       = "v1.0.0"
)

// Handler implements the Coinbase Rosetta v1.4.14 Data & Construction API.
type Handler struct {
	blockchain  string
	network     string
	chainID     uint64
	nodeVersion string
	engine      *consensus.Engine
	state       *state.DB
	pool        *mempool.Mempool
	blockStore  *storage.BlockStore
	peersFn     func() int
	peerIDsFn   func() []string
	broadcastFn func(*core.Transaction)
}

// SetChainID configures the active chain ID used by Construction API metadata and validation.
func (h *Handler) SetChainID(chainID uint64) {
	if h != nil && chainID > 0 {
		h.chainID = chainID
	}
}

func (h *Handler) effectiveChainID() uint64 {
	if h == nil || h.chainID == 0 {
		return core.ChainID
	}
	return h.chainID
}

// SetNodeVersion configures the node software version reported by /network/options.
func (h *Handler) SetNodeVersion(ver string) {
	if h != nil && ver != "" {
		h.nodeVersion = ver
	}
}

func (h *Handler) effectiveNodeVersion() string {
	if h == nil || h.nodeVersion == "" {
		return NodeVersion
	}
	return h.nodeVersion
}

// SetBlockStore attaches an indexed BlockStore for historical /block lookups.
func (h *Handler) SetBlockStore(bs *storage.BlockStore) {
	h.blockStore = bs
}

// SetPeerIDsFn attaches a callback returning real connected P2P peer ID strings.
func (h *Handler) SetPeerIDsFn(fn func() []string) {
	h.peerIDsFn = fn
}

// SetNetwork updates the Rosetta network identifier label (e.g. "mainnet" or "testnet").
func (h *Handler) SetNetwork(network string) {
	if network != "" {
		h.network = network
	}
}

// NewHandler constructs a production-ready Rosetta API handler.
func NewHandler(
	engine *consensus.Engine,
	st *state.DB,
	pool *mempool.Mempool,
	peersFn func() int,
	broadcastFn func(*core.Transaction),
) *Handler {
	return &Handler{
		blockchain:  "oenexa",
		network:     "mainnet",
		engine:      engine,
		state:       st,
		pool:        pool,
		peersFn:     peersFn,
		broadcastFn: broadcastFn,
	}
}

// RegisterRoutes registers all standard Rosetta routes onto an http.ServeMux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/network/list", h.handleNetworkList)
	mux.HandleFunc("/network/status", h.handleNetworkStatus)
	mux.HandleFunc("/network/options", h.handleNetworkOptions)
	mux.HandleFunc("/account/balance", h.handleAccountBalance)
	mux.HandleFunc("/block", h.handleBlock)
	mux.HandleFunc("/block/transaction", h.handleBlockTransaction)
	mux.HandleFunc("/mempool", h.handleMempool)
	mux.HandleFunc("/mempool/transaction", h.handleMempoolTransaction)
	mux.HandleFunc("/construction/derive", h.handleConstructionDerive)
	mux.HandleFunc("/construction/preprocess", h.handleConstructionPreprocess)
	mux.HandleFunc("/construction/metadata", h.handleConstructionMetadata)
	mux.HandleFunc("/construction/payloads", h.handleConstructionPayloads)
	mux.HandleFunc("/construction/parse", h.handleConstructionParse)
	mux.HandleFunc("/construction/combine", h.handleConstructionCombine)
	mux.HandleFunc("/construction/hash", h.handleConstructionHash)
	mux.HandleFunc("/construction/submit", h.handleConstructionSubmit)
}

func (h *Handler) writeJSON(w http.ResponseWriter, status int, val interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(val)
}

func (h *Handler) writeError(w http.ResponseWriter, rosettaErr *Error) {
	// Coinbase Rosetta v1.4.14 mandates HTTP 500 for Rosetta Error objects.
	h.writeJSON(w, http.StatusInternalServerError, rosettaErr)
}

func (h *Handler) writeTransportError(w http.ResponseWriter, rosettaErr *Error) {
	h.writeJSON(w, http.StatusBadRequest, rosettaErr)
}

const maxRosettaRequestBody = 4 << 20 // 4 MiB

var errRosettaBodyTooLarge = errors.New("request body exceeds maximum allowed size")

func requirePost(w http.ResponseWriter, r *http.Request) bool {
	if r == nil || r.Method == http.MethodPost {
		return true
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return false
	}
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

func readBody(r *http.Request, target interface{}) error {
	if r == nil || r.Body == nil {
		return errors.New("empty request body")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRosettaRequestBody+1))
	if err != nil {
		return err
	}
	if len(body) > maxRosettaRequestBody {
		return errRosettaBodyTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	return dec.Decode(target)
}

func (h *Handler) checkNetwork(net NetworkIdentifier) bool {
	if h == nil {
		return false
	}
	return strings.EqualFold(net.Blockchain, h.blockchain) && strings.EqualFold(net.Network, h.network)
}

func (h *Handler) engineHeight() uint64 {
	if h == nil || h.engine == nil {
		return 0
	}
	return h.engine.Height()
}

func (h *Handler) lookupBlockByHeight(height uint64) *core.Block {
	if h == nil {
		return nil
	}
	if h.engine != nil {
		if blk := h.engine.BlockByHeight(height); blk != nil {
			return blk
		}
	}
	if h.blockStore != nil {
		if stored, err := h.blockStore.GetBlockByHeight(height); err == nil {
			return stored
		}
	}
	return nil
}

func (h *Handler) lookupBlockByHash(hash [crypto.HashSize]byte) *core.Block {
	if h == nil {
		return nil
	}
	if h.engine != nil {
		if blk := h.engine.BlockByHash(hash); blk != nil {
			return blk
		}
	}
	if h.blockStore != nil {
		if stored, err := h.blockStore.GetBlock(hash); err == nil {
			return stored
		}
	}
	return nil
}

// safeHeightToInt64 converts a uint64 block height to int64 without wrap-around.
func safeHeightToInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v) // #nosec G115 -- guarded by MaxInt64 check above
}
