package rpc

import (
	"encoding/json"
	"math"
	"testing"
)

func TestBlockHeightParameter(t *testing.T) {
	for input, want := range map[string]uint64{
		"[0]": 0, "[9007199254740993,true]": 9007199254740993, "[18446744073709551615]": math.MaxUint64,
		`["42"]`: 42, `["0X2a",false]`: 42, `["earliest"]`: 0,
		`["latest"]`: 6, `["safe"]`: 6, `["finalized"]`: 6,
	} {
		t.Run("Given "+input+", When parsing a height, Then preserve the exact value", func(t *testing.T) {
			// Given
			params := json.RawMessage(input)
			// When
			got, ok := parseBlockHeight(params, func() uint64 { return 7 })
			// Then
			if !ok || got != want {
				t.Fatalf("height %d accepted %v, want %d", got, ok, want)
			}
		})
	}
	for _, input := range []string{"[]", "null", "[null]", "[false]", "[-1]", "[1.5]", "[1e3]", "[18446744073709551616]", `["0x"]`, `["42x"]`, `[""]`, `["latest"]`, "{}", "[{}]", "["} {
		t.Run("Given "+input+" and an empty chain, When parsing, Then reject the request", func(t *testing.T) {
			// Given
			params := json.RawMessage(input)
			// When
			_, ok := parseBlockHeight(params, func() uint64 { return 0 })
			// Then
			if ok {
				t.Fatal("unexpected height")
			}
		})
	}
}
