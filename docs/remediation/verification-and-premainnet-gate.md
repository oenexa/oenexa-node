# OENEXA Node — Incremental Verification Controls & Pre-Mainnet Audit Gate

> Part of the [Engineering Remediation Plan & Notes](../REMEDIATION_PLAN_AND_NOTES.md).

## 5. Incremental Verification & Task-Deduplication Controls

Completed phases are locked at the verified commits above and do not require manual re-testing unless their source packages or transitive dependencies change:

* **Dependency-Aware Delta Runner (`scripts/delta-check.sh`):**
  * `changed-pkgs [base-ref]` computes modified Go package directories plus all transitive reverse dependents via `go list`, automatically expanding to `./...` only when root build/lint/workflow files (`go.mod`, `go.sum`, `Makefile`, `.golangci.yml`, `.github/workflows/*`, `scripts/delta-check.sh`) change.
  * `test-changed` and `fuzz-changed` execute tests and fuzz targets strictly for affected packages (plus `deploy/extractions/oenexa-identity` only when touched).
  * `stamp <task> <scopes...> -- <cmd...>` and `stamp-pkgs` record SHA-256 content-addressed fingerprints in `.cache/stamps/` (git-ignored under `.cache/`), skipping already-finished unchanged tasks with `[cached/skipped]`. Set `DELTA_FORCE=1` (or run `clean-stamps`) to force re-execution.
* **Local Workflow (`Makefile`):**
  * `make test`, `make test-submodules`, and `make verify` now retain Go's native build/test cache instead of forcing `-count=1` on unchanged packages.
  * `make test-changed`, `make test-race-changed`, `make fuzz-changed`, `make test-stamp`, and `make verify-stamp` run only unverified/affected tasks locally; `make test-full`, `make verify-full`, and `make release` remain explicit uncached full gates.
* **CI/CD Optimization (`.github/workflows/ci.yml`):**
  * **Docs-Only Fast Path:** Commits/PRs changing only `*.md` / `docs/**` still verify line ceiling (`< 385` lines) and secret/cross-repo checks while skipping redundant Go builds, scanners, race/fuzz tests, Docker image builds, and VPS redeploys (keeping required `quality-and-tests` status green).
  * **Tool & Docker Layer Caching:** Caches `golangci-lint`, `gosec`, and `govulncheck` binaries + `~/.cache/golangci-lint` via `actions/cache@v4`, and enables GitHub Actions Buildx layer caching (`type=gha`) in `build-and-push`.
  * **Scoped PR Verification vs. Full Branch Gates:** Pull requests run `-race` tests and fuzz targets scoped via `delta-check.sh`, while pushes to `main`/`develop` and `workflow_dispatch` preserve the full uncached `-race` and fuzz smoke suites.

---

## 19. Remaining Pre-Mainnet & Governance Gate (Outside Automated Implementation)

1. **Independent Third-Party Circuit Audit Execution & Public MPC Trusted Setup Ceremony Sign-Off:** Tooling and fail-closed verification gates (`Phase 7.10`) are shipped, while automated production defaults remain `[zk] enabled = false`. Before setting `[zk] enabled = true` on public mainnet or activating ZK-validity L2 batches in production, independent cryptographers must audit all `internal/zk` R1CS circuits (`ShieldCircuit`, `UnshieldCircuit`, `ShieldedTransferCircuit`, `RollupTxStepCircuit`), execute a public multi-party trusted setup ceremony via `oenexa-node zk mpc`, and co-sign `ceremony_manifest.json` (`attest-audit`) for verification via `require_audit_manifest = true` and `trusted_audit_pubkeys`. Note: Groth16 BN254 relies on pairing assumptions (pre-quantum, whereas L1 `ML-DSA-65`/`ML-KEM-768`/`SHA-3-256` remain NIST Category-3 post-quantum); any future migration to post-quantum transparent SNARK/STARK proving systems or mainnet activation requires formal governance sign-off and legal/compliance review per [`docs/RELEASE_CHECKLIST.md`](../RELEASE_CHECKLIST.md).
