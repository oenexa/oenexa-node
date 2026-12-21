package oracle

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

// Supported sovereign valuation pairs for OENEXA Layer-1.
var SovereignValuationPairs = map[string]string{
	"ONXC":      "usd",
	"ONXC-USD":  "usd",
	"ONXC-EUR":  "eur",
	"ONXC-GBP":  "gbp",
	"ONXC-JPY":  "jpy",
	"ONXC-CHF":  "chf",
	"ONXC-USDC": "usd",
}

// MaxOracleClockSkew bounds accepted report timestamps ahead of local clock.
const MaxOracleClockSkew = 30 * time.Second

// OracleReport represents an attestation submitted by a decentralized validator oracle node.
// Each report is cryptographically signed using NIST ML-DSA-65 post-quantum signatures.
type OracleReport struct {
	Reporter  [crypto.AddressSize]byte `json:"reporter"`
	Pair      string                   `json:"pair"`
	Price     uint64                   `json:"price"` // price in base micro-units (e.g. 1.00 USD = 1_000_000)
	Timestamp int64                    `json:"timestamp"`
	Signature []byte                   `json:"signature"`
}

func (r *OracleReport) signingPayload() []byte {
	var buf []byte
	buf = append(buf, []byte("OENEXA_ORACLE_V1:")...)
	buf = append(buf, r.Reporter[:]...)
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], uint32(len(r.Pair))) // #nosec G115 -- pair ticker is bounded string
	buf = append(buf, b4[:]...)
	buf = append(buf, r.Pair...)
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], r.Price)
	buf = append(buf, b8[:]...)
	// #nosec G115 -- canonical two's-complement timestamp bytes
	binary.BigEndian.PutUint64(b8[:], uint64(r.Timestamp))
	buf = append(buf, b8[:]...)
	return buf
}

// Sign signs the OracleReport using the reporter's ML-DSA-65 private key.
func (r *OracleReport) Sign(privKey []byte) error {
	if r == nil {
		return errors.New("oracle report is nil")
	}
	sig, err := crypto.Sign(privKey, r.signingPayload())
	if err != nil {
		return err
	}
	r.Signature = sig
	return nil
}

// Verify checks the ML-DSA-65 signature against pubKey and asserts pubKey maps to Reporter.
func (r *OracleReport) Verify(pubKey []byte) error {
	if r == nil {
		return errors.New("oracle report is nil")
	}
	if len(pubKey) != crypto.PublicKeySize {
		return errors.New("invalid oracle reporter public key length")
	}
	if crypto.Hash256(pubKey) != r.Reporter {
		return errors.New("oracle reporter address does not match public key")
	}
	ok, err := crypto.Verify(pubKey, r.signingPayload(), r.Signature)
	if err != nil || !ok {
		return errors.New("invalid oracle ML-DSA-65 signature")
	}
	return nil
}

// OracleNode represents an off-chain oracle client that fetches sovereign valuation
// data from live HTTPS feeds and submits ML-DSA-65 attested reports to ONX Chain.
// Requires live market listing/feed connectivity; no synthetic prices are emitted.
type OracleNode struct {
	NodeID      string
	StakeAmount uint64
	RPCEndpoint string
	wallet      *crypto.Wallet
	httpClient  *http.Client
}

// NewNode initializes a new sovereign oracle client worker.
func NewNode(id string, stake uint64, rpc string) *OracleNode {
	return &OracleNode{
		NodeID:      id,
		StakeAmount: stake,
		RPCEndpoint: rpc,
		httpClient: &http.Client{
			Timeout: 5 * time.Second,
		},
	}
}

// NewSignedNode initializes an oracle client carrying a signing wallet for authenticated RPC submissions.
func NewSignedNode(id string, stake uint64, rpc string, w *crypto.Wallet) *OracleNode {
	n := NewNode(id, stake, rpc)
	n.wallet = w
	return n
}

type coinGeckoSimplePrice map[string]map[string]float64

// FetchSovereignPrice fetches live valuation data for supported ONXC pairs via CoinGecko
// (`ids=oenexa`) and fails closed when the feed is unreachable or the pair is unlisted.
func (n *OracleNode) FetchSovereignPrice(pair string) (uint64, error) {
	upper := strings.ToUpper(strings.TrimSpace(pair))
	curr, ok := SovereignValuationPairs[upper]
	if !ok {
		return 0, fmt.Errorf("unknown sovereign pair %q; supported pairs: ONXC, ONXC-USD, ONXC-EUR, ONXC-GBP, ONXC-JPY, ONXC-CHF, ONXC-USDC", pair)
	}

	url := "https://api.coingecko.com/api/v3/simple/price?ids=oenexa&vs_currencies=" + curr

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, fmt.Errorf("build sovereign price request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := n.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("sovereign price feed request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("sovereign price feed returned status %d", resp.StatusCode)
	}

	const maxOracleBody = 1 << 20 // 1 MiB
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOracleBody))
	if err != nil {
		return 0, fmt.Errorf("read sovereign price response: %w", err)
	}

	var prices coinGeckoSimplePrice
	if err := json.Unmarshal(body, &prices); err != nil {
		return 0, fmt.Errorf("parse sovereign price response: %w", err)
	}

	val, exists := prices["oenexa"][curr]
	if !exists {
		return 0, fmt.Errorf("valuation for pair %q (%q) not returned by feed", pair, curr)
	}
	scaled := val * 1_000_000
	if math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 || math.IsInf(scaled, 0) || scaled >= float64(math.MaxUint64) {
		return 0, fmt.Errorf("invalid price value %v for pair %q", val, pair)
	}

	rounded := math.Round(scaled)
	if rounded < 1 {
		return 0, fmt.Errorf("price value %v below minimum micro-unit resolution", val)
	}
	return uint64(rounded), nil
}

// FetchFinancialData is the backward-compatible entry point for querying sovereign pair prices.
func (n *OracleNode) FetchFinancialData(ticker string) (uint64, error) {
	return n.FetchSovereignPrice(ticker)
}

// AggregateReports computes a Byzantine fault-tolerant median from multiple unsigned oracle reports.
// For authenticated quorum aggregation, use AggregateSignedReports.
func AggregateReports(reports []*OracleReport) (uint64, error) {
	if len(reports) == 0 {
		return 0, errors.New("no oracle reports provided for aggregation")
	}

	seenReporters := make(map[[crypto.AddressSize]byte]bool, len(reports))
	prices := make([]uint64, 0, len(reports))
	expectedPair := ""
	for i, r := range reports {
		if r == nil {
			return 0, fmt.Errorf("nil oracle report at index %d", i)
		}
		if r.Pair != "" {
			if expectedPair == "" {
				expectedPair = r.Pair
			} else if r.Pair != expectedPair {
				return 0, fmt.Errorf("conflicting oracle pairs %q vs %q at index %d", expectedPair, r.Pair, i)
			}
		}
		if seenReporters[r.Reporter] {
			return 0, fmt.Errorf("duplicate oracle reporter at index %d", i)
		}
		seenReporters[r.Reporter] = true
		prices = append(prices, r.Price)
	}
	sort.Slice(prices, func(i, j int) bool {
		return prices[i] < prices[j]
	})

	n := len(prices)
	if n%2 == 1 {
		return prices[n/2], nil
	}
	low, high := prices[n/2-1], prices[n/2]
	return low + (high-low)/2, nil
}

// AggregateSignedReports verifies trusted reporter identities, ML-DSA-65 signatures,
// report freshness bounds (within maxAge of now), and returns the BFT median price.
func AggregateSignedReports(
	reports []*OracleReport,
	trustedReporters map[[crypto.AddressSize]byte][]byte,
	maxAge time.Duration,
	now time.Time,
) (uint64, error) {
	if len(reports) == 0 {
		return 0, errors.New("no oracle reports provided for aggregation")
	}
	if len(trustedReporters) == 0 {
		return 0, errors.New("no trusted oracle reporters configured")
	}
	if maxAge <= 0 {
		return 0, errors.New("maxAge must be positive")
	}

	requiredQuorum := len(trustedReporters)/2 + 1
	if len(reports) < requiredQuorum {
		return 0, fmt.Errorf("insufficient oracle quorum: got %d, require %d of %d", len(reports), requiredQuorum, len(trustedReporters))
	}

	expectedPair := ""
	for i, r := range reports {
		if r == nil {
			return 0, fmt.Errorf("nil oracle report at index %d", i)
		}
		if strings.TrimSpace(r.Pair) == "" {
			return 0, fmt.Errorf("report %d missing pair", i)
		}
		if expectedPair == "" {
			expectedPair = r.Pair
		} else if r.Pair != expectedPair {
			return 0, fmt.Errorf("conflicting oracle pair %q vs %q at index %d", expectedPair, r.Pair, i)
		}
		if r.Price == 0 {
			return 0, fmt.Errorf("report %d zero price rejected", i)
		}
		pubKey, trusted := trustedReporters[r.Reporter]
		if !trusted {
			return 0, fmt.Errorf("untrusted oracle reporter at index %d", i)
		}
		if err := r.Verify(pubKey); err != nil {
			return 0, fmt.Errorf("report %d verification failed: %w", i, err)
		}
		repTime := time.Unix(r.Timestamp, 0)
		if repTime.After(now.Add(MaxOracleClockSkew)) {
			return 0, fmt.Errorf("report %d timestamp %d is too far in the future", i, r.Timestamp)
		}
		if now.Sub(repTime) > maxAge {
			return 0, fmt.Errorf("report %d timestamp %d exceeds max age %v", i, r.Timestamp, maxAge)
		}
	}
	return AggregateReports(reports)
}

// FetchESGScore retrieves verified corporate ESG and carbon offset scores.
// Enforces a strict zero-mock policy: returns an error until a live certified registry is wired.
func (n *OracleNode) FetchESGScore(companyID string) (uint64, error) {
	return 0, fmt.Errorf("esg registry integration pending certified enterprise provider for %q", companyID)
}

// SubmitTransaction signs and dispatches an oracle update over JSON-RPC to n.RPCEndpoint.
func (n *OracleNode) SubmitTransaction(contractAddr string, val uint64) error {
	if n == nil {
		return errors.New("oracle node is nil")
	}
	if strings.TrimSpace(contractAddr) == "" {
		return errors.New("target contract address cannot be empty")
	}
	if strings.TrimSpace(n.RPCEndpoint) == "" {
		return errors.New("oracle RPC endpoint is not configured")
	}
	if n.wallet == nil || len(n.wallet.PrivateKey) != crypto.PrivateKeySize {
		return errors.New("oracle signing wallet not configured")
	}

	report := &OracleReport{
		Reporter:  n.wallet.Address,
		Pair:      contractAddr,
		Price:     val,
		Timestamp: time.Now().Unix(),
	}
	if err := report.Sign(n.wallet.PrivateKey); err != nil {
		return fmt.Errorf("sign oracle submission: %w", err)
	}

	rpcBody := struct {
		JSONRPC string        `json:"jsonrpc"`
		Method  string        `json:"method"`
		Params  []interface{} `json:"params"`
		ID      int           `json:"id"`
	}{
		JSONRPC: "2.0",
		Method:  "oenexa_submitOracleReport",
		Params:  []interface{}{report, n.wallet.PublicKey},
		ID:      1,
	}
	payload, err := json.Marshal(rpcBody)
	if err != nil {
		return fmt.Errorf("marshal oracle RPC request: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, n.RPCEndpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build oracle RPC request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := n.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("oracle RPC submission failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	const maxResp = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResp))
	if err != nil {
		return fmt.Errorf("read oracle RPC response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("oracle RPC returned HTTP %d", resp.StatusCode)
	}
	var rpcResp struct {
		Error interface{} `json:"error"`
	}
	if err := json.Unmarshal(raw, &rpcResp); err != nil {
		return fmt.Errorf("invalid oracle RPC JSON response: %w", err)
	}
	if rpcResp.Error != nil {
		return fmt.Errorf("oracle RPC error: %v", rpcResp.Error)
	}
	return nil
}
