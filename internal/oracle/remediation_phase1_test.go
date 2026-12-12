package oracle

import (
	"testing"
	"time"

	"github.com/oenexa/oenexa/internal/crypto"
)

func TestPhase1_Oracle_QuorumPairHomogeneityAndMaxAgeGuards(t *testing.T) {
	w1, _ := crypto.NewWallet()
	w2, _ := crypto.NewWallet()
	w3, _ := crypto.NewWallet()

	trusted := map[[crypto.AddressSize]byte][]byte{
		w1.Address: w1.PublicKey,
		w2.Address: w2.PublicKey,
		w3.Address: w3.PublicKey,
	}

	now := time.Unix(1_750_000_000, 0)
	r1 := &OracleReport{Reporter: w1.Address, Pair: "ONXC-USD", Price: 1_500_000, Timestamp: now.Unix()}
	_ = r1.Sign(w1.PrivateKey)

	// 1. Single report below quorum (need 2 of 3) must fail.
	if _, err := AggregateSignedReports([]*OracleReport{r1}, trusted, 60*time.Second, now); err == nil {
		t.Fatal("expected quorum error for 1-of-3 oracle report")
	}

	// 2. Non-positive maxAge must fail closed.
	r2 := &OracleReport{Reporter: w2.Address, Pair: "ONXC-USD", Price: 1_700_000, Timestamp: now.Unix()}
	_ = r2.Sign(w2.PrivateKey)
	if _, err := AggregateSignedReports([]*OracleReport{r1, r2}, trusted, 0, now); err == nil {
		t.Fatal("expected error for zero maxAge")
	}

	// 3. Mixed pairs across reports must fail.
	rWrongPair := &OracleReport{Reporter: w3.Address, Pair: "ONXC-JPY", Price: 220_000_000, Timestamp: now.Unix()}
	_ = rWrongPair.Sign(w3.PrivateKey)
	if _, err := AggregateSignedReports([]*OracleReport{r1, rWrongPair}, trusted, 60*time.Second, now); err == nil {
		t.Fatal("expected cross-pair report rejection")
	}

	// 4. Homogeneous pair with majority quorum passes.
	got, err := AggregateSignedReports([]*OracleReport{r1, r2}, trusted, 60*time.Second, now)
	if err != nil || got != 1_600_000 {
		t.Fatalf("expected 1600000 median, got %d (err=%v)", got, err)
	}
}
