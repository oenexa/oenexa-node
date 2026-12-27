package main

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/oenexa/oenexa/internal/core"
)

type rpcReq struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      int         `json:"id"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// rpcCall sends a JSON-RPC 2.0 request and returns the decoded Result.
func rpcCall(endpoint, method string, params interface{}) (map[string]interface{}, error) {
	u, err := url.ParseRequestURI(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid RPC endpoint %q", endpoint)
	}
	body, err := json.Marshal(rpcReq{
		JSONRPC: "2.0",
		ID:      1,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequest(http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	token := flagRPCToken
	if token == "" {
		token = os.Getenv("ONXC_RPC_TOKEN")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	// #nosec G107 -- CLI operator-specified RPC endpoint validated for http/https scheme
	httpResp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", endpoint, err)
	}
	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			fmt.Printf("WARN: could not close HTTP response body: %v\n", err)
		}
	}(httpResp.Body)

	data, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if httpResp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d from %s: %s", httpResp.StatusCode, endpoint, strings.TrimSpace(string(data)))
	}

	var resp rpcResp
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("RPC error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	var result map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(resp.Result))
	dec.UseNumber()
	if err := dec.Decode(&result); err != nil {
		// Might be a scalar (e.g. onxc_blockHeight returns uint64).
		return map[string]interface{}{"value": string(resp.Result)}, nil
	}
	return result, nil
}

func fetchBaseFee(endpoint string) (uint64, error) {
	result, err := rpcCall(endpoint, "onxc_gasPrice", nil)
	if err != nil {
		return 0, err
	}
	return extractUint64(result, "base_fee"), nil
}

func extractString(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func extractUint64(m map[string]interface{}, key string) uint64 {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case json.Number:
			if parsed, err := strconv.ParseUint(n.String(), 10, 64); err == nil {
				return parsed
			}
		case string:
			if parsed, err := strconv.ParseUint(strings.TrimSpace(n), 10, 64); err == nil {
				return parsed
			}
		case float64:
			if n >= 0 {
				return uint64(n)
			}
		case uint64:
			return n
		}
	}
	return 0
}

func printMap(m map[string]interface{}) {
	for k, v := range m {
		fmt.Printf("  %-25s: %v\n", k, v)
	}
}

func gobEncodeTx(tx *core.Transaction) ([]byte, error) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(tx); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
