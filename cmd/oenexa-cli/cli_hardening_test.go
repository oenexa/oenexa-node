package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
)

func TestCLI_FixedPointDecimalParsing(t *testing.T) {
	cases := []struct {
		in      string
		want    uint64
		wantErr bool
	}{
		{"1", 1 * core.OneONXC, false},
		{"1.5", 1_500_000_000, false},
		{"0.000000001", 1, false},
		// Float64 loses precision above 2^53 (~9e15), fixed-point integer math stays exact!
		{"99999999.999999999", 99_999_999_999_999_999, false},
		{"1.234567891", 1_234_567_891, false},
		{"0", 0, true},
		{"-1", 0, true},
		{"1.0000000001", 0, true},
		{"1e20", 0, true},
		{"NaN", 0, true},
		{"999999999999.0", 0, true}, // overflows uint64 nano-ONXC
	}
	for _, tc := range cases {
		got, err := parseONXCToNano(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseONXCToNano(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("parseONXCToNano(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestCLI_KeystoreAndBearerTokenSupport(t *testing.T) {
	w, _ := crypto.NewWallet()
	ksPath := filepath.Join(t.TempDir(), "wallet.json")
	if err := keystore.Encrypt(ksPath, "test-passphrase-1", w); err != nil {
		t.Fatal(err)
	}

	loaded, err := loadWalletFromKeystore(ksPath, "test-passphrase-1")
	if err != nil {
		t.Fatalf("loadWalletFromKeystore: %v", err)
	}
	defer loaded.Zeroize()
	if loaded.Address != w.Address {
		t.Fatal("loaded keystore address mismatch")
	}

	// Verify Bearer auth header forwarded by callRPCWithAuth.
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = rw.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	}))
	defer srv.Close()

	if _, err := callRPCWithAuth(srv.URL, "rpc-secret-123", "onxc_chainInfo", nil); err != nil {
		t.Fatalf("callRPCWithAuth: %v", err)
	}
	if gotAuth != "Bearer rpc-secret-123" {
		t.Fatalf("expected Bearer auth header, got %q", gotAuth)
	}
}
