package sdk

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// ClientConfig configures a production ONX Chain JSON-RPC 2.0 client.
type ClientConfig struct {
	Endpoint     string
	AuthToken    string
	Timeout      time.Duration
	MaxRetries   int
	RetryBackoff time.Duration
	HTTPClient   *http.Client
}

// Client communicates with an ONX Chain node over JSON-RPC 2.0 with context
// cancellation, typed errors, Bearer authentication, and safe read-only retries.
type Client struct {
	endpoint     string
	authToken    string
	maxRetries   int
	retryBackoff time.Duration
	httpClient   *http.Client
	reqSeq       atomic.Uint64
}

var idempotentReadMethods = map[string]bool{
	"onxc_chainInfo":              true,
	"onxc_getBalance":             true,
	"onxc_getTransactionCount":    true,
	"onxc_blockByHeight":          true,
	"onxc_blockByHash":            true,
	"onxc_getTransactionByHash":   true,
	"onxc_getTransactionReceipt":  true,
	"onxc_getAddressTransactions": true,
	"onxc_feeEstimate":            true,
	"onxc_getCirculatingSupply":   true,
	"onxc_verifyPayment":          true,
}

// NewClient constructs a validated JSON-RPC client.
func NewClient(cfg ClientConfig) (*Client, error) {
	ep := strings.TrimSpace(cfg.Endpoint)
	if ep == "" {
		return nil, errors.New("sdk: empty RPC endpoint")
	}
	parsed, err := url.Parse(ep)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("sdk: invalid RPC endpoint URL %q", ep)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: timeout}
	}
	backoff := cfg.RetryBackoff
	if backoff <= 0 {
		backoff = 200 * time.Millisecond
	}
	retries := cfg.MaxRetries
	if retries < 0 {
		retries = 0
	}
	return &Client{
		endpoint:     ep,
		authToken:    strings.TrimSpace(cfg.AuthToken),
		maxRetries:   retries,
		retryBackoff: backoff,
		httpClient:   httpClient,
	}, nil
}

type rpcRequest struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      uint64      `json:"id"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *RPCError       `json:"error"`
}

// Call invokes an arbitrary JSON-RPC 2.0 method and decodes result into out.
// Safe idempotent reads automatically retry transient transport/5xx errors;
// non-idempotent broadcast methods never retry automatically.
func (c *Client) Call(ctx context.Context, method string, params interface{}, out interface{}) error {
	if c == nil {
		return errors.New("sdk: nil client")
	}
	if params == nil {
		params = []interface{}{}
	}
	attempts := 1
	if idempotentReadMethods[method] && c.maxRetries > 0 {
		attempts += c.maxRetries
	}

	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			wait := c.retryBackoff * time.Duration(1<<(attempt-1))
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}

		retryable, err := c.callOnce(ctx, method, params, out)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retryable || ctx.Err() != nil {
			return err
		}
	}
	return lastErr
}

func (c *Client) callOnce(ctx context.Context, method string, params interface{}, out interface{}) (bool, error) {
	bodyBytes, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      c.reqSeq.Add(1),
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}

	resp, err := c.httpClient.Do(req) // #nosec G107 -- endpoint validated as http/https URL in NewClient
	if err != nil {
		return true, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return true, err
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return true, &RPCError{HTTPStatus: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	}
	if resp.StatusCode != http.StatusOK {
		return false, &RPCError{HTTPStatus: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	}

	var envelope rpcResponse
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return false, fmt.Errorf("sdk: decode rpc response: %w", err)
	}
	if envelope.Error != nil {
		envelope.Error.HTTPStatus = resp.StatusCode
		return false, envelope.Error
	}
	if out == nil {
		return false, nil
	}
	trimmed := bytes.TrimSpace(envelope.Result)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, ErrNotFound
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return false, fmt.Errorf("sdk: decode %s result: %w", method, err)
	}
	return false, nil
}

// ChainInfo retrieves live node chain telemetry.
func (c *Client) ChainInfo(ctx context.Context) (*ChainInfo, error) {
	var out ChainInfo
	if err := c.Call(ctx, "onxc_chainInfo", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Balance retrieves an account's exact balance in atomic nano-ONXC.
func (c *Client) Balance(ctx context.Context, addr Address) (*BalanceDetail, error) {
	var out BalanceDetail
	if err := c.Call(ctx, "onxc_getBalance", []string{addr.Hex()}, &out); err != nil {
		return nil, err
	}
	if out.BalanceStr != "" {
		if parsed, err := strconv.ParseUint(out.BalanceStr, 10, 64); err == nil {
			out.BalanceNano = parsed
		}
	}
	return &out, nil
}

// Nonce retrieves the next expected transaction nonce for addr.
func (c *Client) Nonce(ctx context.Context, addr Address) (uint64, error) {
	var out struct {
		Nonce uint64 `json:"nonce"`
	}
	if err := c.Call(ctx, "onxc_getTransactionCount", []string{addr.Hex()}, &out); err != nil {
		return 0, err
	}
	return out.Nonce, nil
}

// FeeEstimate retrieves EIP-1559 fee guidance from the node.
func (c *Client) FeeEstimate(ctx context.Context) (*FeeEstimate, error) {
	var out FeeEstimate
	if err := c.Call(ctx, "onxc_feeEstimate", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BlockByHeight fetches a finalized block by height.
func (c *Client) BlockByHeight(ctx context.Context, height uint64) (*Block, error) {
	var out Block
	if err := c.Call(ctx, "onxc_blockByHeight", []uint64{height}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BlockByHash fetches a finalized block by its SHA-3-256 hash.
func (c *Client) BlockByHash(ctx context.Context, hash Hash) (*Block, error) {
	var out Block
	if err := c.Call(ctx, "onxc_blockByHash", []string{hash.Hex()}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TransactionByHash fetches a finalized transaction by hash (returns ErrNotFound if unknown).
func (c *Client) TransactionByHash(ctx context.Context, hash Hash) (*TransactionInfo, error) {
	var out TransactionInfo
	if err := c.Call(ctx, "onxc_getTransactionByHash", []string{hash.Hex()}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TransactionReceipt fetches a finalized execution receipt (returns ErrNotFound if unknown).
func (c *Client) TransactionReceipt(ctx context.Context, hash Hash) (*Receipt, error) {
	var out Receipt
	if err := c.Call(ctx, "onxc_getTransactionReceipt", []string{hash.Hex()}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddressTransactions fetches paginated finalized history for an address.
func (c *Client) AddressTransactions(ctx context.Context, addr Address, offset, limit int) (*AddressTransactionsPage, error) {
	var out AddressTransactionsPage
	if err := c.Call(ctx, "onxc_getAddressTransactions", []interface{}{addr.Hex(), offset, limit}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CirculatingSupply fetches deterministic supply accounting at the committed tip.
func (c *Client) CirculatingSupply(ctx context.Context) (*SupplyInfo, error) {
	var out SupplyInfo
	if err := c.Call(ctx, "onxc_getCirculatingSupply", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SendRawTransaction encodes tx in canonical ONXTX01 binary format and broadcasts it.
func (c *Client) SendRawTransaction(ctx context.Context, tx *Transaction) (Hash, error) {
	if tx == nil {
		return Hash{}, errors.New("sdk: nil transaction")
	}
	bin, err := tx.EncodeBinary()
	if err != nil {
		return Hash{}, err
	}
	return c.SendRawHex(ctx, "0x"+hex.EncodeToString(bin))
}

// SendRawHex broadcasts a pre-encoded hex transaction via onxc_sendRawTransaction.
func (c *Client) SendRawHex(ctx context.Context, rawHex string) (Hash, error) {
	var out struct {
		TxHash string `json:"tx_hash"`
	}
	if err := c.Call(ctx, "onxc_sendRawTransaction", []string{rawHex}, &out); err != nil {
		return Hash{}, err
	}
	return ParseHash(out.TxHash)
}

// FinalityStatus checks whether txHash has reached deterministic BFT finality on-chain.
func (c *Client) FinalityStatus(ctx context.Context, txHash Hash) (*FinalityStatus, error) {
	rcpt, err := c.TransactionReceipt(ctx, txHash)
	if errors.Is(err, ErrNotFound) {
		return &FinalityStatus{TxHash: txHash, Finalized: false}, nil
	}
	if err != nil {
		return nil, err
	}
	blkNum, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimPrefix(rcpt.BlockNumber, "0x"), "0X"), 16, 64)
	if err != nil {
		return nil, fmt.Errorf("sdk: parse receipt blockNumber %q: %w", rcpt.BlockNumber, err)
	}
	info, err := c.ChainInfo(ctx)
	if err != nil {
		return nil, err
	}
	var confs uint64
	if info.Height > blkNum {
		confs = info.Height - blkNum
	}
	return &FinalityStatus{
		TxHash:        txHash,
		Finalized:     true,
		Success:       strings.EqualFold(rcpt.Status, "0x1"),
		BlockHeight:   blkNum,
		BlockHash:     rcpt.BlockHash,
		Confirmations: confs,
		Receipt:       rcpt,
	}, nil
}

// WaitForFinality polls FinalityStatus until the transaction is finalized in a BFT block or ctx expires.
func (c *Client) WaitForFinality(ctx context.Context, txHash Hash, pollInterval time.Duration) (*FinalityStatus, error) {
	if pollInterval <= 0 {
		pollInterval = 500 * time.Millisecond
	}
	for {
		st, err := c.FinalityStatus(ctx, txHash)
		if err != nil {
			return nil, err
		}
		if st.Finalized {
			return st, nil
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, ErrFinalityTimeout
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
