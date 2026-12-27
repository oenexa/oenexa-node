package rosetta

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// POST /network/list
func (h *Handler) handleNetworkList(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	resp := &NetworkListResponse{
		NetworkIdentifiers: []*NetworkIdentifier{
			{
				Blockchain: h.blockchain,
				Network:    h.network,
			},
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /network/status
func (h *Handler) handleNetworkStatus(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req struct {
		NetworkIdentifier NetworkIdentifier `json:"network_identifier"`
	}
	if err := readBody(r, &req); err != nil {
		if errors.Is(err, errRosettaBodyTooLarge) {
			h.writeTransportError(w, ErrInvalidPayload)
			return
		}
		h.writeError(w, ErrInvalidNetwork)
		return
	}
	if !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	height := h.engineHeight()
	var currentBlk *core.Block
	if height > 0 {
		currentBlk = h.lookupBlockByHeight(height - 1)
	}
	genesisBlk := h.lookupBlockByHeight(0)

	var curIndex int64
	var curHash string
	var curTimestamp int64

	if currentBlk != nil {
		curIndex = safeHeightToInt64(currentBlk.Header.Height)
		curHash = crypto.ToHex(currentBlk.Hash)
		curTimestamp = currentBlk.Header.Timestamp / 1e6 // convert ns to ms
	}

	var genIndex int64
	var genHash string
	if genesisBlk != nil {
		genIndex = safeHeightToInt64(genesisBlk.Header.Height)
		genHash = crypto.ToHex(genesisBlk.Hash)
	}

	var oldestIdent *BlockIdentifier
	if h.blockStore != nil {
		if prunedBelow, pErr := h.blockStore.PrunedBelow(); pErr == nil && prunedBelow > 0 {
			if oldBlk := h.lookupBlockByHeight(prunedBelow); oldBlk != nil {
				oldestIdent = &BlockIdentifier{
					Index: safeHeightToInt64(oldBlk.Header.Height),
					Hash:  crypto.ToHex(oldBlk.Hash),
				}
			}
		}
	}

	peerList := make([]*Peer, 0)
	if h.peerIDsFn != nil {
		for _, id := range h.peerIDsFn() {
			peerList = append(peerList, &Peer{PeerID: id})
		}
	} else if h.peersFn != nil {
		pCount := h.peersFn()
		for i := 0; i < pCount; i++ {
			peerList = append(peerList, &Peer{PeerID: fmt.Sprintf("peer-%d", i+1)})
		}
	}

	synced := currentBlk != nil
	stage := "synced"
	resp := &NetworkStatusResponse{
		CurrentBlockIdentifier: BlockIdentifier{
			Index: curIndex,
			Hash:  curHash,
		},
		CurrentBlockTimestamp: curTimestamp,
		GenesisBlockIdentifier: BlockIdentifier{
			Index: genIndex,
			Hash:  genHash,
		},
		OldestBlockIdentifier: oldestIdent,
		SyncStatus: &SyncStatus{
			CurrentIndex: &curIndex,
			Stage:        &stage,
			Synced:       &synced,
		},
		Peers: peerList,
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /network/options
func (h *Handler) handleNetworkOptions(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req struct {
		NetworkIdentifier NetworkIdentifier `json:"network_identifier"`
	}
	if err := readBody(r, &req); err != nil {
		if errors.Is(err, errRosettaBodyTooLarge) {
			h.writeTransportError(w, ErrInvalidPayload)
			return
		}
		h.writeError(w, ErrInvalidNetwork)
		return
	}
	if !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	resp := &NetworkOptionsResponse{
		Version: Version{
			RosettaVersion: RosettaAPIVersion,
			NodeVersion:    h.effectiveNodeVersion(),
		},
		Allow: AllowConfiguration{
			OperationStatuses: []*OperationStatus{
				{Status: "SUCCESS", Successful: true},
				{Status: "REVERTED", Successful: false},
			},
			OperationTypes: []string{
				"TRANSFER",
				"FEE",
				"BLOCK_REWARD",
				"STAKE",
				"UNSTAKE",
				"SHIELD",
				"UNSHIELD",
				"CONTRACT_DEPLOY",
				"CONTRACT_CALL",
			},
			Errors: []*Error{
				ErrInvalidNetwork,
				ErrBlockNotFound,
				ErrTxNotFound,
				ErrInvalidAccount,
				ErrInvalidPayload,
				ErrBroadcastFailed,
				ErrInternal,
			},
			HistoricalBalanceLookup: false,
			MempoolCoins:            false,
		},
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /mempool
func (h *Handler) handleMempool(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req struct {
		NetworkIdentifier NetworkIdentifier `json:"network_identifier"`
	}
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	txIDs := make([]*TransactionIdentifier, 0)
	if h.pool != nil {
		limit := h.pool.Len()
		if limit < 1000 {
			limit = 1000
		}
		for _, tx := range h.pool.Pending(limit) {
			txIDs = append(txIDs, &TransactionIdentifier{Hash: crypto.ToHex(tx.Hash)})
		}
	}

	h.writeJSON(w, http.StatusOK, &MempoolResponse{TransactionIdentifiers: txIDs})
}

// POST /mempool/transaction
func (h *Handler) handleMempoolTransaction(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req MempoolTransactionRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	targetHash := strings.TrimPrefix(strings.ToLower(req.TransactionIdentifier.Hash), "0x")
	if h.pool != nil {
		limit := h.pool.Len()
		if limit < 1000 {
			limit = 1000
		}
		for _, tx := range h.pool.Pending(limit) {
			if crypto.ToHex(tx.Hash) == targetHash {
				h.writeJSON(w, http.StatusOK, &MempoolTransactionResponse{
					Transaction: h.convertCoreTxToRosetta(tx),
				})
				return
			}
		}
	}

	h.writeError(w, ErrTxNotFound)
}
