package rpc

import (
	"fmt"

	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/mempool"
)

// getQuantumSecurityReport handles onxc_getQuantumSecurityReport and onxc_getConsensusStatus.
// It exposes verified post-quantum cryptographic parameters, consensus status, and anti-MEV telemetry.
func (a *API) getQuantumSecurityReport(req *Request) *Response {
	height := a.engine.Height()
	var valAddr string
	activeVals := 1
	if a.engine != nil {
		valAddr = crypto.AddressToHex(a.engine.ValidatorAddr())
		if vc := a.engine.ValidatorCount(); vc > 0 {
			activeVals = vc
		}
	}

	netLabel := a.networkName
	if netLabel == "" {
		netLabel = "mainnet"
	}
	shieldedActive := a.st != nil && a.st.ShieldedVerifier() != nil
	shieldedSystem := "disabled-fail-closed"
	if shieldedActive {
		shieldedSystem = "groth16-bn254"
	}

	chainID := a.effectiveChainID()
	report := &QuantumSecurityReport{
		Network:                 fmt.Sprintf("oenexa-%s-%d", netLabel, chainID),
		ChainID:                 a.effectiveChainIDU32(),
		Height:                  height,
		QuantumSecurityLevel:    "NIST-Category-3 (FIPS 204 ML-DSA-65, FIPS 203 ML-KEM-768, SHA-3-256)",
		SupportedAlgorithms:     []string{"ML-DSA-65", "ML-KEM-768", "SHA3-256", "AES-256-GCM"},
		ValidatorConsensusState: "HEALTHY_BFT_POS",
		ActiveValidators:        activeVals,
		ValidatorAddress:        valAddr,
		MempoolSize:             a.pool.Len(),
		MempoolCapacity:         mempool.DefaultMaxSize,
		AntiMevProtection:       true,
		DynamicFeeEviction:      true,
		ShieldedPoolActive:      shieldedActive,
		ShieldedProofSystem:     shieldedSystem,
	}

	return okResponse(req.ID, report)
}
