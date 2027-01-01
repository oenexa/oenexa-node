# ONXC public launch plan

**Decision on 2027-01-01 — NO-GO for mainnet, public distribution, trading and liquidity.** Proceed with isolated engineering rehearsals. Open a public testnet only after gates 0–2 below. This is an internal decision document, not an offer, release authorization or commitment to a date.

| Decision | Who signs | Earliest acceptable evidence |
| --- | --- | --- |
| Public testnet, network 2 | Protocol lead, security, operations, legal | Reproducible test genesis, independent peers, isolated keys and no-value terms |
| Native mainnet, network 1 | Protocol, validator operators, security, treasury, legal and release chair | Gates 0–5, including signed external reviews and a successful dress rehearsal |
| Distribution, custody, exchange credit, trading or liquidity | Separate written approvals per activity, provider and jurisdiction | Gate 6 and all applicable [release checklist](RELEASE_CHECKLIST.md) controls |
| Shielded transfers, ZK rollups and bridges | Separate governance and independent specialist review | Remain disabled. Record formal exclusion from the candidate and verify rejection on every live path. No unapproved waiver. |

## GEN-01 through GEN-05 engineering update

The [ceremony implementation and rehearsal guide](MAINNET_GENESIS.md) supersedes the startup behavior described in the original baseline. The candidate now requires a verified manifest for network 1. Operator independence, production custody, live approvals, independent builds and external sign-off remain outstanding. The launch decision remains NO-GO.

## Baseline and evidence

Reviewed main at `ef7185698f99980e37d849572aab259603100c18` after PR #14. Its tree and local `cba2398` both resolve to `92e10b55f993fda4351386c3dc4c129121f26c75`. The checks below ran against that tree with Go 1.27.5 on Windows amd64. No release tags were returned by the fetch and no workflow runs were returned for this merge SHA. Treat release and CI evidence as unverified. Repeat on the exact candidate.

```sh
export GOWORK=off CGO_ENABLED=0
go run -mod=readonly ./cmd/node config validate --config configs/mainnet.toml
go run -mod=readonly ./cmd/node config validate --config configs/testnet.toml
go test -mod=readonly -count=1 -timeout=5m ./internal/core ./internal/node ./internal/config ./internal/consensus ./internal/storage ./internal/rpc ./cmd/healthcheck ./internal/rosetta ./internal/contracts/mainnet
```

Both templates passed with zero bootstrap peers and ZK off. All nine packages passed. These checks do not prove that independent operators initialize the same network or that a transfer is safe to credit. The [listing dossier](EXCHANGE_LISTING_DOSSIER.md) still lacks canonical seed identities and a mainnet genesis hash.

## 0. First 48 hours — freeze scope and assign owners

- Release chair names an accountable person and alternate for every gate. Open one tracked issue per gate, attach the evidence record below and schedule a weekly review. Do not book a sale, exchange date or promotional campaign.
- Product and counsel identify the responsible entity, jurisdictions, target users and whether each activity is contemplated. Default to a native chain with no sale, bridge, third-party custody or promise of listing. Record a separate decision for each.
- Engineering confirms whether any network with real assets already exists. If it does, stop fresh-genesis work for that network and commission a migration review. Never overwrite an existing data directory.
- Commission the independent L1 review now. Agree audit scope, retest window, public disclosure policy, incident contacts and budget for auditors, infrastructure, legal review and 24/7 operations.

## 1. First engineering milestone — make genesis reproducible

**Baseline blocker at ef71856.** [Node startup](../internal/node/init_storage.go) calls `DefaultGenesisConfig`. That [constructor](../internal/core/genesis.go) distributes the premine among validators. An empty validator list falls back to the local wallet. The separate `NewMainnetGenesisConfig` constructor allocates the three reserves. A passing [constructor test](../internal/core/tokenomics_property_test.go) cannot prove the daemon uses it. Different fresh nodes can consequently start with different ownership or roots.

| Work item | Owner | Acceptance test required before merge |
| --- | --- | --- |
| GEN-01. Capture the failure | Node QA | Start two isolated fresh nodes with distinct local wallets and the same approved fixture. Assert identical genesis hash, state root, validator identities, powers and balances. Prove missing mainnet input cannot create a chain. |
| GEN-02. Load one approved manifest | Protocol | Require a versioned signed manifest for network 1. Bind chain ID, approved timestamp, protocol version, ordered validator identities, public keys, weights, reserve addresses, allocations and expected genesis hash/root. Verify signatures against independently pinned governance keys. Reject a missing, mismatched or unsigned file before writing state. No local-wallet fallback. |
| GEN-03. Align consensus and restart | Consensus and storage | [Validator initialization](../internal/node/init_network.go) assigns power 1. Enforce equal approved weights or implement and review weighted initialization. Reconcile the complete roster on disk and on restart. Reject wrong network, altered keys, duplicate validators, unexpected powers and mismatched persisted genesis. A block hash alone does not establish the entire roster. |
| GEN-04. Verify exact supply | Treasury and independent reviewer | Check integer base units, distinct controlled addresses, balance proofs, first reward, both sides of each halving and final emission. Reject any extra allocation. Reconcile state, RPC, explorer and treasury exports independently. |
| GEN-05. Sign the ceremony record | Release chair and operators | Two independent builds reproduce the manifest digest, genesis hash and state root from public inputs. Verify reserve control offline, record signers and publish public verification instructions. Keep private keys, backups and recovery material out of all records. |

Use failing Given/When/Then tests first, followed by implementation, full coverage of changed paths, independent code review and the repository quality gates. Preserve an isolated development mode for disposable networks.

### Monetary decisions before publishing a whitepaper

The [schedule](../internal/core/tokenomics.go) and [cap](../internal/core/types.go) specify 10,000,000 ONXC at genesis, split into 5,000,000 treasury, 3,000,000 liquidity reserve and 2,000,000 staking bootstrap. These are intended allocations. Require proof of actual balances before publishing them as funded. A reserve is not authorization to deploy liquidity.

- The first 1,000,000 rewarded blocks issue 45 ONXC each. At a sustained two seconds per block, that is about **23.15 days** and **55,000,000 gross ONXC including genesis** before burns. Obtain explicit economic review of the issuance speed, validator concentration and selling pressure before freezing parameters.
- The 32-era integer schedule gives 99,999,999.969 ONXC maximum gross issuance against a 100,000,000 cap. Report minted, burned, locked, vested and circulating amounts separately. Publish the circulation methodology, custody thresholds, unlock dates and conflicts of interest. Avoid guaranteed yield, price or deflation claims.
- Approve any changes before the ceremony. Changing consensus parameters invalidates prior candidate evidence and requires a fresh rehearsal.

## 2. Private rehearsal — proposed minimum 72 continuous hours

Operations builds an isolated network 2 from [testnet configuration](../configs/testnet.toml). Use at least four independently operated equal-power validators, two independent seeds and two observers across failure domains. Record operator control as well as hosting diversity. A single operator must not control one third or more of voting power.

1. Supply verified seed multiaddresses, separate data paths, ports, network IDs and keys. No production secrets or redeemable test balances. Confirm independent peers can join from a clean system with the published instructions.
2. Keep validator RPC private. Place public read endpoints behind TLS, request limits and abuse monitoring. Restrict administrative methods and metrics. Exercise authentication, malformed requests, overload and rate limiting on isolated fixtures.
3. Compare block hashes and state roots at the same committed index. Stop one of four validators and verify progress with three. Simulate lost quorum in isolation and confirm safe halt and convergence after recovery. Reject any conflicting finalization.
4. Restore a backup to a non-signing observer. Verify database integrity, catch-up, account balances and signer high-water-mark preservation. Prove the old signer is fenced before any replacement signs. Never start two signers with one key.
5. Demonstrate alerts for stalled height, peer isolation, state divergence, disk pressure and failed readiness. Record detection, acknowledgement and recovery times. Require no divergent roots, unexplained issuance, duplicate signing or unresolved critical/high findings.

## 3. Public testnet — proposed minimum 30 consecutive stable days

Publish no-value terms, reset policy, faucet limits, verified downloads, test chain ID, genesis hash, seeds, explorer, status page, support and responsible disclosure contacts. Never promise conversion to mainnet coins. Open participation gradually and invite independent operators to reproduce genesis and sync.

| Journey | Required evidence |
| --- | --- |
| Wallet to explorer | Valid, failed, pending and duplicate transfers reconcile by hash, fee and receipt. Confirm wrong-network transactions are rejected. Label demonstration data and remove fabricated success or online states from public flows. |
| Node to Core | Count 8 means last index 7. Compare a fixed hash and root after reconnect, restart and backfill. Missing blocks must keep the checkpoint unchanged. Test replay without duplicate credit. |
| Exchange integration | [Rosetta conversion](../internal/rosetta/data_block.go) initializes success when a receipt is missing. Require unknown/pending handling, actual fees and receipt-backed settlement. Keep native credit held until compliance, custody, ledger and reconciliation controls are independently verified. |
| Resilience | Publish daily uptime, block interval distribution, sync lag, peer diversity and incident history. Proposed targets are at least 99.9% successful public read probes, zero conflicting commits, zero unreconciled balances and a successful recovery drill. Count downtime from independent monitors. |

Reset the observation window after a consensus or monetary change. Retest affected services after any other material change. Publish a testnet report and outstanding issues before inviting mainnet operators.

## 4. Independent release review — runs alongside testnet

| Reviewer | Evidence to attach | Stop condition |
| --- | --- | --- |
| QA and build engineering | [Release checklist](RELEASE_CHECKLIST.md) and [change guide](NODE_CHANGE_GUIDE.md) on the candidate SHA, full race suite, all six fuzz targets, coverage reports against policy, chaos/soak, dependency, secret and vulnerability scans, reproducible binaries and container digests, SBOM, signed checksums and independent verification | Missing report, unreviewed finding, failed required gate or different artifact |
| External security firm | Signed scope covering consensus, state, networking, VM, RPC, signing, key storage, release trust, dependency and supply controls. Include remediation commits and independent retest. Document cryptography limitations by feature. | Open critical/high issue, unverified fix or unaudited active component |
| Counsel and compliance | Written decision per country and activity covering classification, offering, admission to trading, advertising, disclosures, licensing, sanctions, AML, privacy, taxes and distribution restrictions. Record deadlines, filings, receipts and excluded markets. Review testnet communications before public access. | Unresolved applicability, missing approval or misleading public statement |
| Treasury | Independently verified control of reserves, separation of duties, signer recovery drill, published allocations, lockups, spending policy and signed resolutions | Unexplained balance or unilateral release path |
| Operations and incident lead | Production DNS, seed identities, certificate monitoring, on-call roster, status page, time synchronization, restore report, alert delivery and signed emergency contacts | Shared failure domain threatens quorum or recovery is untested |

For EU review, counsel should check applicability of [MiCA Article 4 on public offers](https://www.esma.europa.eu/publications-and-data/interactive-single-rulebook/mica/article-4-offers-public-crypto-assets-other) and [Article 5 on admission to trading](https://www.esma.europa.eu/publications-and-data/interactive-single-rulebook/mica/article-5-admission-trading-crypto-assets) separately. Use [FATF guidance](https://www.fatf-gafi.org/en/publications/Fatfrecommendations/Guidance-rba-virtual-assets-2021.html) as background for a local service-provider assessment. No classification or exemption is assumed.

## 5. Mainnet decision and controlled start

The following windows are relative to an approved start, not a calendar promise. If reviews take longer, move the date.

- **T−14 days.** Freeze release candidate and proposed [mainnet settings](../configs/mainnet.toml). Rehearse on an isolated clone using disposable keys. Rebuild independently. Exercise rollback before any public state exists.
- **T−7 days.** Verify actual public validator identities, reserve control, signed manifest, network separation, artifact signatures and recovery contacts. Publish only approved public hashes, installation instructions, risks, economic disclosures and status channels. Respect any longer legal notice period.
- **T−24 hours.** Release chair verifies each evidence record against the exact artifact and manifest. Reviewers sign individually. Missing, stale or disputed evidence means postpone. Confirm more than two thirds of voting power can participate without a common point of control.
- **T0.** Operators verify artifacts offline, initialize without signing, compare genesis and state roots, then authorize signing in a coordinated window. Compare independent observers at blocks 0, 1, 10 and 100. Verify rewards, actual fees and reserve balances. A public network may allow transfers immediately. Never rely on a UI switch to prevent them.
- **First 72 hours.** Staff continuous incident response. Publish operational updates and reconcile issuance, burns and transfers daily. Keep managed deposits, withdrawals and trading closed. Review again at day 7 and day 30.

**Abort procedure.** Before first signing, cancel on any mismatch and replace the candidate through review. After public finalization, preserve evidence and signer high-water marks. Isolate affected infrastructure, suspend managed credits, notify operators and publish an incident update. Resume only after quorum-safe recovery and independent reconciliation. Never reset genesis, rewind finalized funds or restore an older signing state to recover availability.

## 6. Separate market-access decision

A functioning chain does not approve an offering. Require counsel-approved communications and jurisdiction controls before any distribution. Before enabling managed financial services, verify identity, business verification where applicable, sanctions and PEP screening, risk, fraud and compliance approvals, double-entry reconciliation, withdrawal limits and tested incident holds. Require successful end-to-end trials with test funds and the relevant venue's written acceptance.

Keep the liquidity reserve untouched until a separate signed treasury decision specifies amount, counterparty, mandate, limits, monitoring and termination rights. Publish material relationships. No price promises, artificial volume or implied listing. Bridge or shielded activation requires the additional controls in the release checklist, including independent audit and any required ceremony.

## Decision record to copy for each gate

| Field | Required entry |
| --- | --- |
| Scope | Gate, network, jurisdiction, included features, disabled features |
| Identity | Candidate SHA, artifact digest, manifest digest, genesis hash, state root |
| Verification | Tests, measured results, external reports, rehearsal dates, evidence links |
| Exceptions | Open risks, owner, due date, stop trigger and recovery procedure |
| Approval | Named reviewer, independent countersigner, UTC timestamp, expiry and signed decision |
| Change control | Evidence invalidated by this change and checks to repeat |

A blank record remains blocked. Store restricted material in the approved evidence system. Publish only approved summaries and public verification material.
