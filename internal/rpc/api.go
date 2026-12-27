package rpc

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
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

func (a *API) engineHeight() uint64 {
	if a == nil || a.engine == nil {
		return 0
	}
	return a.engine.Height()
}

func (a *API) poolLen() int {
	if a == nil || a.pool == nil {
		return 0
	}
	return a.pool.Len()
}

func (a *API) effectiveTipHeight() uint64 {
	tipHeight := a.engineHeight()
	if a != nil && a.blockStore != nil {
		if hasTip, err := a.blockStore.HasTip(); err == nil && hasTip {
			if storedTip, _, tErr := a.blockStore.GetTip(); tErr == nil && storedTip+1 > tipHeight {
				tipHeight = storedTip + 1
			}
		}
	}
	return tipHeight
}

func (a *API) lookupBlockByHeight(height uint64) *core.Block {
	if a == nil {
		return nil
	}
	if a.engine != nil {
		if blk := a.engine.BlockByHeight(height); blk != nil {
			return blk
		}
	}
	if a.blockStore != nil {
		if stored, err := a.blockStore.GetBlockByHeight(height); err == nil {
			return stored
		}
	}
	return nil
}

func (a *API) cumulativeBurnedFees(height uint64) uint64 {
	if a == nil || a.engine == nil || height == 0 {
		return 0
	}
	a.burnedMu.Lock()
	defer a.burnedMu.Unlock()
	if height < a.burnedCacheHeight {
		a.burnedCacheHeight = 0
		a.burnedCacheNano = 0
	}
	for i := a.burnedCacheHeight; i < height; i++ {
		blk := a.lookupBlockByHeight(i)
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
		return okResponse(req.ID, a.engineHeight())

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
	case "onxc_verifyWalletBindingSignature":
		return a.verifyWalletBindingSignature(req)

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
		return okResponse(req.ID, "0x"+strconv.FormatUint(a.effectiveChainID(), 16))
	case "net_version":
		return okResponse(req.ID, strconv.FormatUint(a.effectiveChainID(), 10))
	case "web3_clientVersion":
		return okResponse(req.ID, "Oenexa/v"+strings.TrimPrefix(a.version, "v"))

	default:
		return errResponse(req.ID, CodeMethodNotFound, fmt.Sprintf("method %q not found", req.Method))
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Helpers
// ─────────────────────────────────────────────────────────────────────────────

func trimHexPrefix(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X") {
		return s[2:]
	}
	return s
}

func txToInfo(tx *core.Transaction, timestamp int64) *TxInfo {
	return &TxInfo{
		Hash:      "0x" + crypto.ToHex(tx.Hash),
		Type:      uint8(tx.Type),
		Version:   tx.Version,
		Nonce:     tx.Nonce,
		From:      "0x" + crypto.AddressToHex(tx.From),
		To:        "0x" + crypto.AddressToHex(tx.To),
		Amount:    tx.Amount,
		GasLimit:  tx.GasLimit,
		GasPrice:  tx.GasPrice,
		Timestamp: timestamp,
		DataHex:   "0x" + hex.EncodeToString(tx.Data),
	}
}

func blockToInfo(blk *core.Block) *BlockInfo {
	prevHash := crypto.ToHex(blk.Header.PrevHash)
	validatorAddr := crypto.AddressToHex(blk.Header.ValidatorAddr)
	txs := make([]*TxInfo, 0, len(blk.Txs))
	for _, tx := range blk.Txs {
		txs = append(txs, txToInfo(tx, blk.Header.Timestamp))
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

var knownRPCMethods = map[string]struct{}{
	"onxc_getShieldedBalance": {}, "onxc_getShieldedWitness": {}, "onxc_getTurnstileStatus": {},
	"onxc_getCirculatingSupply": {}, "eth_circulatingSupply": {}, "onxc_getTotalSupply": {},
	"eth_totalSupply": {}, "onxc_getTokenomics": {}, "onxc_getStakingInfo": {},
	"onxc_chainInfo": {}, "onxc_getQuantumSecurityReport": {}, "onxc_getConsensusStatus": {},
	"onxc_recentBlocks": {}, "onxc_getLatestBlocks": {}, "onxc_blockByHeight": {},
	"eth_getBlockByNumber": {}, "onxc_blockByHash": {}, "onxc_blockHeight": {},
	"eth_blockNumber": {}, "onxc_getBalance": {}, "eth_getBalance": {},
	"onxc_getTransactionCount": {}, "eth_getTransactionCount": {}, "onxc_getAddressTransactions": {},
	"onxc_sendRawTransaction": {}, "eth_sendRawTransaction": {}, "onxc_call": {},
	"eth_call": {}, "onxc_getTransactionReceipt": {}, "eth_getTransactionReceipt": {},
	"onxc_getTransactionByHash": {}, "eth_getTransactionByHash": {}, "onxc_verifyPayment": {},
	"onxc_verifyWalletBindingSignature": {}, "onxc_getDelegations": {}, "onxc_getTotalDelegated": {},
	"onxc_feeEstimate": {}, "onxc_gasPrice": {}, "eth_gasPrice": {},
	"eth_chainId": {}, "net_version": {}, "web3_clientVersion": {},
}

// MetricMethodLabel returns a bounded Prometheus method label to prevent unbounded
// metric cardinality DoS from arbitrary unknown JSON-RPC method names.
func (a *API) MetricMethodLabel(method string) string {
	if _, ok := knownRPCMethods[method]; ok {
		return method
	}
	return "unknown"
}

// gobDecodeTx decodes either canonical ONXTX01 binary encoding or legacy gob encoding.
func gobDecodeTx(raw []byte) (*core.Transaction, error) {
	return core.DecodeRawTransaction(raw)
}

// GobEncodeTx encodes a transaction to raw bytes suitable for sendRawTransaction.
func GobEncodeTx(tx *core.Transaction) ([]byte, error) {
	if tx == nil {
		return nil, errors.New("nil transaction")
	}
	return tx.MarshalGob()
}
