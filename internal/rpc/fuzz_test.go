package rpc

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
	"github.com/oenexa/oenexa/internal/state"
)

// FuzzJSONRPCDispatch ensures arbitrary HTTP/JSON payloads against JSON-RPC
// and Rosetta endpoints never trigger unhandled panics.
func FuzzJSONRPCDispatch(f *testing.F) {
	w, _ := crypto.NewWallet()
	vs, _ := consensus.NewValidatorSet([]*consensus.Validator{
		{Address: w.Address, PublicKey: w.PublicKey, VotingPower: 1},
	})
	st := state.NewStateDB()
	genesis := core.DefaultGenesisConfig([][crypto.AddressSize]byte{w.Address}).Build()
	eng := consensus.NewEngine(w.Address, w.PublicKey, w.PrivateKey, vs, st, mempool.New(100), genesis, nil, nil)
	api := NewAPI(eng, st, mempool.New(100), nil, nil, "fuzz")
	srv := NewServer("127.0.0.1:0", api, 0, 0)
	srv.SetRateLimit(1_000_000, 1_000_000)

	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"onxc_blockHeight","params":null}`))
	f.Add([]byte(`[{"jsonrpc":"2.0","id":1,"method":"onxc_gasPrice"},{"jsonrpc":"2.0","id":2,"method":"unknown_method"}]`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":"x","method":"onxc_getBalance","params":["invalid"]}`))
	f.Add([]byte(`{`))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, body []byte) {
		for _, target := range []string{"/", "/network/status", "/account/balance"} {
			req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
		}
	})
}
