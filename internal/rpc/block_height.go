package rpc

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Decode only the first parameter. A trailing compatibility flag must never
// cause a uint64 height to take a lossy trip through float64.
func parseBlockHeight(params json.RawMessage, chainHeight func() uint64) (uint64, bool) {
	var args []json.RawMessage
	if json.Unmarshal(params, &args) != nil || len(args) == 0 {
		return 0, false
	}
	var token string
	if err := json.Unmarshal(args[0], &token); err != nil {
		height, parseErr := strconv.ParseUint(string(args[0]), 10, 64)
		return height, parseErr == nil
	}
	switch token {
	case "earliest":
		return 0, true
	case "latest", "safe", "finalized":
		size := chainHeight()
		if size == 0 {
			return 0, false
		}
		return size - 1, true
	}
	base := 10
	if strings.HasPrefix(token, "0x") || strings.HasPrefix(token, "0X") {
		token = token[2:]
		base = 16
	}
	height, err := strconv.ParseUint(token, base, 64)
	return height, err == nil
}
