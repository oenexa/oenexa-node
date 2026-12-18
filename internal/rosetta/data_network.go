package rosetta

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
)

// POST /network/list
func (h *Handler) handleNetworkList(w http.ResponseWriter, r *http.Request) {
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
	var req struct {
		NetworkIdentifier NetworkIdentifier `json:"network_identifier"`
	}
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	height := h.engine.Height()
	var currentBlk *core.Block
	if height > 0 {
		currentBlk = h.engine.BlockByHeight(height - 1)
	}
	genesisBlk := h.engine.BlockByHeight(0)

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

	var peerList []*Peer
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
		Peers: peerList,
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// POST /network/options
func (h *Handler) handleNetworkOptions(w http.ResponseWriter, r *http.Request) {
	resp := &NetworkOptionsResponse{
		Version: Version{
			RosettaVersion: RosettaAPIVersion,
			NodeVersion:    NodeVersion,
		},
		Allow: AllowConfiguration{
			OperationStatuses: []*OperationStatus{
				{Status: "SUCCESS", Successful: true},
				{Status: "REVERTED", Successful: false},
			},
			OperationTypes: []string{
				"TRANSFER",
				"FEE",
				"STAKE",
				"UNSTAKE",
				"SHIELD",
				"UNSHIELD",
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
	var req struct {
		NetworkIdentifier NetworkIdentifier `json:"network_identifier"`
	}
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	var txIDs []*TransactionIdentifier
	if h.pool != nil {
		for _, tx := range h.pool.Pending(1000) {
			txIDs = append(txIDs, &TransactionIdentifier{Hash: crypto.ToHex(tx.Hash)})
		}
	}

	h.writeJSON(w, http.StatusOK, &MempoolResponse{TransactionIdentifiers: txIDs})
}

// POST /mempool/transaction
func (h *Handler) handleMempoolTransaction(w http.ResponseWriter, r *http.Request) {
	var req MempoolTransactionRequest
	if err := readBody(r, &req); err != nil || !h.checkNetwork(req.NetworkIdentifier) {
		h.writeError(w, ErrInvalidNetwork)
		return
	}

	targetHash := strings.TrimPrefix(strings.ToLower(req.TransactionIdentifier.Hash), "0x")
	if h.pool != nil {
		for _, tx := range h.pool.Pending(1000) {
			if crypto.ToHex(tx.Hash) == targetHash {
				h.writeJSON(w, http.StatusOK, &MempoolTransactionResponse{
					Transaction: convertCoreTxToRosetta(tx),
				})
				return
			}
		}
	}

	h.writeError(w, ErrTxNotFound)
}
