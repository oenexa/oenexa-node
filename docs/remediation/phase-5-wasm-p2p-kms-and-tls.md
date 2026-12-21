# OENEXA Node Remediation — Phase 5 (Deterministic WASM, WAN P2P, KMS & RPC TLS)

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

## 7. Phase 5 Detailed Implementation Notes (Deterministic WASM, WAN P2P, Persistent KMS & RPC TLS)

* **`internal/vm/{vm.go, context.go, host.go, metering.go, metering_determinism.go, metering_body.go, metering_sections.go}`:**
  * Disabled `CoreFeatureSIMD` and `CoreFeatureNonTrappingFloatToIntConversion` in `NewVM`'s `wazero` runtime config and added bytecode determinism checks (`validateTypeSectionDeterminism`, `validateImportSectionDeterminism`, `validateGlobalSectionDeterminism`, body opcode/local/blocktype checks) rejecting all `f32`/`f64`/`v128` types, constants, arithmetic, conversions, and saturating truncations before compilation.
  * Added per-call distinct storage write tracking (`ExecutionContext.RecordStorageWrite` bounded by `MaxStorageWritesPerCall = 1024`, `ErrStorageQuotaExceeded`) inside `hostSet`.
* **`internal/config/config.go` & `internal/p2p/{node.go, wan_options.go}` & `internal/node/init_network.go`:**
  * Added `P2PConfig.{EnableNAT, StaticRelays}`, `RPCConfig.{TLSCertFile, TLSKeyFile, AdminToken, AdminMethods}`, and `KMSConfig` TOML configuration sections.
  * Implemented `NewNodeWithOptions` (`buildWANLibp2pOptions`, `parseExternalMultiaddr`) wiring `libp2p.AddrsFactory` for `ExternalAddr` advertisements plus `NATPortMap`, `EnableNATService`, `EnableHolePunching`, and `EnableAutoRelayWithStaticRelays` for non-loopback nodes.
* **`internal/consensus/{signer.go, kms_client.go}` & `internal/node/init_consensus.go`:**
  * Added `OpenPersistentKMSSigner` (pairing remote signing with disk-fsynced `validator_hwm.json` anti-slashing state) and `NewHTTPKMSSignerFn` supporting HTTPS/mTLS client certificates, custom CA roots, Bearer auth, and non-loopback HTTP rejection.
* **`internal/rpc/{types.go, server.go, server_security.go, server_handlers.go}`:**
  * Extracted HTTP security headers, CORS, Bearer auth, rate-limiting, native TLS (`SetTLS` + TLS 1.3 `ListenAndServeTLS`), and admin-method Bearer scoping (`SetAdminAuth`, `CodeUnauthorized = -32001` across single and batch requests) into `server_security.go`.
