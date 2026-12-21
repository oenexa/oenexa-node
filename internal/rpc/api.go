package rpc

import (
	"bytes"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"sync"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
	"github.com/oenexa/oenexa/internal/vm"
)

// API holds references to node subsystems and handles JSON-RPC method calls.
type API struct {
	engine            *consensus.Engine
	st                *state.DB
	pool              *mempool.Mempool
	execVM            *vm.VM
	blockStore        *storage.BlockStore
	delegationMgr     *consensus.DelegationManager
	peersFn           func() int // returns current peer count
	peerIDsFn         func() []string
	broadcastTxFn     func(*core.Transaction)
	version           string
	networkName       string
	chainID           uint64
	burnedMu          sync.Mutex
	burnedCacheHeight uint64
	burnedCacheNano   uint64
}

// SetPeerIDsFn attaches a callback returning real connected P2P peer IDs.
func (a *API) SetPeerIDsFn(fn func() []string) {
	a.peerIDsFn = fn
}

func (a *API) cumulativeBurnedFees(height uint64) uint64 {
	if a.engine == nil || height == 0 {
		return 0
	}
	a.burnedMu.Lock()
	defer a.burnedMu.Unlock()
	if height < a.burnedCacheHeight {
		a.burnedCacheHeight = 0
		a.burnedCacheNano = 0
	}
	for i := a.burnedCacheHeight; i < height; i++ {
		blk := a.engine.BlockByHeight(i)
		if blk == nil && a.blockStore != nil {
			if stored, err := a.blockStore.GetBlockByHeight(i); err == nil {
				blk = stored
			}
		}
		if blk == nil {
			break
		}
		a.burnedCacheNano += blk.Header.BurnedFees
		a.burnedCacheHeight = i + 1
	}
	return a.burnedCacheNano
}

// SetDelegationManager sets the optional staking delegation manager for the API.
func (a *API) SetDelegationManager(dm *consensus.DelegationManager) {
	a.delegationMgr = dm
}

// SetBlockStore attaches an indexed persistent BlockStore for O(1) lookups and real receipts.
func (a *API) SetBlockStore(bs *storage.BlockStore) {
	a.blockStore = bs
}

// SetNetworkName sets the configured chain network label (e.g. "mainnet", "testnet").
func (a *API) SetNetworkName(name string) {
	a.networkName = name
}

// SetChainID sets the expected EIP-155/ONXC chain ID reported by RPC and enforced on tx submission.
func (a *API) SetChainID(chainID uint64) {
	if a == nil || chainID == 0 {
		return
	}
	a.chainID = chainID
}

func (a *API) effectiveChainID() uint64 {
	if a == nil || a.chainID == 0 {
		return core.ChainID
	}
	return a.chainID
}

func (a *API) effectiveChainIDU32() uint32 {
	id := a.effectiveChainID()
	if id > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(id) // #nosec G115 -- clamped to MaxUint32
}

// NewAPI constructs an API handler.
// peersFn may be nil (peer count will be reported as 0).
func NewAPI(
	engine *consensus.Engine,
	st *state.DB,
	pool *mempool.Mempool,
	execVM *vm.VM,
	peersFn func() int,
	ver string,
) *API {
	if peersFn == nil {
		peersFn = func() int { return 0 }
	}
	return &API{engine: engine, st: st, pool: pool, execVM: execVM, peersFn: peersFn, version: ver}
}

// SetBroadcastTx sets the hook used to broadcast locally submitted transactions over P2P.
func (a *API) SetBroadcastTx(fn func(*core.Transaction)) {
	a.broadcastTxFn = fn
}

// Dispatch routes a parsed request to the appropriate handler.
func (a *API) Dispatch(req *Request) *Response {
	switch req.Method {

	// ── Shielded / Turnstile (Dual-Pool) ───────────────────────────
	case "onxc_getShieldedBalance":
		return a.getShieldedBalance(req)
	case "onxc_getShieldedWitness":
		return a.getShieldedWitness(req)
	case "onxc_getTurnstileStatus":
		return a.getTurnstileStatus(req)
	// ── Tokenomics & Supply (Exchange Integration) ────────────────────────
	case "onxc_getCirculatingSupply", "eth_circulatingSupply":
		return a.getCirculatingSupply(req)
	case "onxc_getTotalSupply", "eth_totalSupply":
		return a.getTotalSupply(req)
	case "onxc_getTokenomics":
		return a.getTokenomics(req)
	case "onxc_getStakingInfo":
		return a.getStakingInfo(req)

	// ── Chain ──────────────────────────────────────────────────────────────
	case "onxc_chainInfo":
		return a.chainInfo(req)
	case "onxc_getQuantumSecurityReport", "onxc_getConsensusStatus":
		return a.getQuantumSecurityReport(req)

	// ── Blocks ─────────────────────────────────────────────────────────────
	case "onxc_recentBlocks", "onxc_getLatestBlocks":
		return a.recentBlocks(req)
	case "onxc_blockByHeight", "eth_getBlockByNumber":
		return a.blockByHeight(req)
	case "onxc_blockByHash":
		return a.blockByHash(req)
	case "onxc_blockHeight", "eth_blockNumber":
		return okResponse(req.ID, a.engine.Height())

	// ── Accounts ───────────────────────────────────────────────────────────
	case "onxc_getBalance", "eth_getBalance":
		return a.getBalance(req)
	case "onxc_getTransactionCount", "eth_getTransactionCount":
		return a.getTransactionCount(req)
	case "onxc_getAddressTransactions":
		return a.getAddressTransactions(req)

	// ── Transactions & L1 Payment Verification ─────────────────────────────
	case "onxc_sendRawTransaction", "eth_sendRawTransaction":
		return a.sendRawTransaction(req)
	case "onxc_call", "eth_call":
		return a.call(req)
	case "onxc_getTransactionReceipt", "eth_getTransactionReceipt":
		return a.getTransactionReceipt(req)
	case "onxc_getTransactionByHash", "eth_getTransactionByHash":
		return a.getTransactionByHash(req)
	case "onxc_verifyPayment":
		return a.verifyPayment(req)

	// ── Staking Delegation ────────────────────────────────────────────────
	case "onxc_getDelegations":
		return a.getDelegations(req)
	case "onxc_getTotalDelegated":
		return a.getTotalDelegated(req)

	// ── Fees ───────────────────────────────────────────────────────────────
	case "onxc_feeEstimate":
		return a.feeEstimate(req)
	case "onxc_gasPrice", "eth_gasPrice":
		return a.gasPrice(req)

	// ── Web3 Compatibility ─────────────────────────────────────────────────
	case "eth_chainId":
		return okResponse(req.ID, fmt.Sprintf("0x%x", a.effectiveChainID()))
	case "net_version":
		return okResponse(req.ID, fmt.Sprintf("%d", a.effectiveChainID()))
	case "web3_clientVersion":
		return okResponse(req.ID, fmt.Sprintf("Oenexa/v%s", strings.TrimPrefix(a.version, "v")))

	default:
		return errResponse(req.ID, CodeMethodNotFound, fmt.Sprintf("method %q not found", req.Method))
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Handler implementations
// ─────────────────────────────────────────────────────────────────────────────

// ─────────────────────────────────────────────────────────────────────────────
// Helpers
// ─────────────────────────────────────────────────────────────────────────────

func blockToInfo(blk *core.Block) *BlockInfo {
	prevHash := crypto.ToHex(blk.Header.PrevHash)
	validatorAddr := crypto.AddressToHex(blk.Header.ValidatorAddr)
	txs := make([]*TxInfo, 0, len(blk.Txs))
	for _, tx := range blk.Txs {
		txs = append(txs, &TxInfo{
			Hash:      "0x" + crypto.ToHex(tx.Hash),
			Type:      uint8(tx.Type),
			Version:   tx.Version,
			Nonce:     tx.Nonce,
			From:      "0x" + crypto.AddressToHex(tx.From),
			To:        "0x" + crypto.AddressToHex(tx.To),
			Amount:    tx.Amount,
			GasLimit:  tx.GasLimit,
			GasPrice:  tx.GasPrice,
			Timestamp: blk.Header.Timestamp,
			DataHex:   "0x" + hex.EncodeToString(tx.Data),
		})
	}
	return &BlockInfo{
		Height:        blk.Header.Height,
		Hash:          crypto.ToHex(blk.Hash),
		PrevHash:      prevHash,
		ParentHash:    prevHash,
		StateRoot:     crypto.ToHex(blk.Header.StateRoot),
		MerkleRoot:    crypto.ToHex(blk.Header.MerkleRoot),
		Timestamp:     blk.Header.Timestamp,
		ValidatorAddr: validatorAddr,
		Proposer:      validatorAddr,
		GasUsed:       blk.Header.GasUsed,
		GasLimit:      blk.Header.GasLimit,
		BaseFee:       blk.Header.BaseFee,
		BurnedFees:    blk.Header.BurnedFees,
		TxCount:       len(blk.Txs),
		Transactions:  txs,
	}
}

// gobDecodeTx decodes a gob-encoded Transaction from raw bytes.
func gobDecodeTx(raw []byte) (*core.Transaction, error) {
	var tx core.Transaction
	if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&tx); err != nil {
		return nil, err
	}
	return &tx, nil
}

// GobEncodeTx encodes a transaction to raw bytes suitable for sendRawTransaction.
func GobEncodeTx(tx *core.Transaction) ([]byte, error) {
	if tx == nil {
		return nil, fmt.Errorf("nil transaction")
	}
	return tx.MarshalGob()
}
