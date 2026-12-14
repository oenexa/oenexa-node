package p2p

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase6_SnapshotStreamResponderAndClient(t *testing.T) {
	wSrv, _ := crypto.NewWallet()
	wCli, _ := crypto.NewWallet()

	nSrv, err := NewNode(NewIdentity(wSrv.PublicKey, wSrv.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		t.Fatal(err)
	}
	nCli, err := NewNode(NewIdentity(wCli.PublicKey, wCli.PrivateKey, "127.0.0.1:0"), 0)
	if err != nil {
		t.Fatal(err)
	}
	nSrv.SetMDNSDisabled(true)
	nCli.SetMDNSDisabled(true)
	defer func() { _ = nSrv.Close(); _ = nCli.Close() }()

	expectedPayload := []byte(`{"version":1,"height":42,"state_root":"00"}`)
	nSrv.SetSnapshotResponder(func() ([]byte, error) {
		return expectedPayload, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := nSrv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := nCli.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := nCli.Connect(ctx, nSrv.ListenAddrs()[0]); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	got, err := nCli.RequestSnapshot(ctx, nSrv.Host().ID())
	if err != nil {
		t.Fatalf("RequestSnapshot: %v", err)
	}
	if !bytes.Equal(got, expectedPayload) {
		t.Fatalf("snapshot payload mismatch: want %q, got %q", expectedPayload, got)
	}

	// Banned peer requests must fail closed without dialing stream.
	nCli.Reputation().Penalize(nSrv.Host().ID(), 200, "test ban")
	if _, err := nCli.RequestSnapshot(ctx, nSrv.Host().ID()); err == nil {
		t.Fatal("expected banned peer snapshot request to fail")
	}
}
