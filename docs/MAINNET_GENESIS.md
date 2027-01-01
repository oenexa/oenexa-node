# Verified mainnet genesis

**Release status — blocked for live use.** These commands support a rehearsal and independent review. No canonical addresses, production keys, hash, external signatures or authorization ship with this repository. Follow the [launch plan](ONXC_PUBLIC_LAUNCH_PLAN.md) and [external release gates](RELEASE_CHECKLIST.md).

## What changed

| Gate | Implementation | Evidence still required |
| --- | --- | --- |
| GEN-01 | [Boot tests](../internal/node/genesis_boot_test.go) start independent observers and restart against the same approved inputs. | Independent operators repeat on clean machines. |
| GEN-02 | [Canonical encoding](../internal/genesis/manifest.go) and [approval verification](../internal/genesis/approval.go) precede wallet and database access on network 1. | Confirm each pinned key and digest through a separate authenticated channel. |
| GEN-03 | [Storage checks](../internal/node/genesis_guard.go) bind each database to the same digest, compare genesis, tip and root, and check snapshot membership. | Restore paired backups in isolation and independently verify the approved public roster. |
| GEN-04 | [Supply tests](../internal/core/launch_supply_test.go) cover both sides of 32 reward eras. [Proof export](../cmd/node/genesis_proofs.go) verifies all three reserve paths. | Treasury confirms control, custody rules and independent balance reconciliation. |
| GEN-05 | [Operator commands](../cmd/node/genesis_cmd.go) prepare, sign, verify and export deterministic public evidence. | Independent builds, named signers, signed external decision and approved publication. |

## 1. Decide whether this is a new chain

Inventory all network IDs, stores, backups, signers and automation first. Network 1 now requires an approved manifest even for observers. A populated store without the paired approvals is incompatible. Stop and request migration review for any existing mainnet or real assets. Do not copy markers into old data or change network IDs to force a boot.

The stock [mainnet template](../configs/mainnet.toml) and the generated configuration in [scaleway-deploy.sh](../scaleway-deploy.sh) contain no approvals. Plain `config validate` checks the TOML configuration only. Before merging, review [automatic deployment](../.github/workflows/ci.yml) with the release owner. If enabled for pushes to main, defer the merge until every target is accounted for. A rolling upgrade from unsigned network 1 is unsafe. Keep testnet 2 and local development 1337 on their own keys, directories and peers.

## 2. Prepare independently

Use the repository-pinned Go toolchain and two independent clean workspaces. Record the source SHA and tool versions. Have operators compare the **ordered** roster before assembly. Run the following in a POSIX shell from the repository root with an existing private working directory named by CEREMONY. The input file contains only public data.

```sh
set -eu
umask 077
export GOWORK=off CGO_ENABLED=0
go version
git rev-parse HEAD
go mod verify
go build -mod=readonly -trimpath -o "$CEREMONY/oenexa-node" ./cmd/node
cd "$CEREMONY"
./oenexa-node genesis prepare input.json genesis.json
```

The UTF-8 draft is one JSON object. Use an integer-preserving tool for nanosecond timestamps. Do not use a floating-point JSON editor. Reject duplicate keys during review. Never enter private keys or seed phrases.

| Draft field | Required contents |
| --- | --- |
| `timestamp_ns` | Positive signed 64-bit Unix timestamp in nanoseconds, approved before signing |
| `treasury`, `liquidity`, `staking` | Three distinct, nonzero 32-byte addresses in lowercase hex without prefixes, separate from validators |
| `validators` | Ordered array of 4–128 unique operators' public entries. The first is the genesis proposer. |
| Each validator | `address` as above, `public_key` as 1,952 bytes of lowercase hex, `voting_power` equal to 1. The derived address must match. |

The initial limits and unanimous signer policy are engineering choices for this version, subject to governance review. Four distinct keys do not establish independent ownership. Verify control and failure domains separately. Unequal initial weights require a new reviewed implementation.

The preparer writes a new compact JSON file with no trailing newline. It binds the version, network 1, protocol, input, three integer nano allocations, block hash and state root. Compare exact bytes and SHA3-256 digest across builders. Preserve the bytes through transfer. Signing rejects modified or noncanonical content even when the file parses. The reader bounds the manifest and draft at 1 MiB.

## 3. Pin trust before signing

Each operator obtains a separate TOML file named `ceremony.toml` from the configuration custodian. Add these fields under the existing `[chain]` table, leaving `validators` and `validator_public_keys` absent. Relative file names resolve from the command working directory. Use absolute paths in operations.

| Setting | Source |
| --- | --- |
| `network_id` | Integer 1 |
| `genesis_manifest` | Local path to the exact approved JSON file |
| `genesis_digest` | Independently verified 64-character lowercase hexadecimal digest |
| `genesis_signers` | TOML string array of 2–16 distinct raw ML-DSA-65 public keys in lowercase hex from the governance registry. Every listed key must sign. |

Protect the configuration separately from the manifest and signature distribution channel. Anyone able to replace all trust pins can redefine the approval policy. Signatures cover the manifest digest, while the signer roster is governed by the independently managed configuration. Verify that every operator uses the same pins. Keep governance keys separate from validator, release and treasury keys.

## 4. Sign offline and verify on clean hosts

Each approved signer uses an existing encrypted, dedicated keystore on an offline host. Provide ONXC_PASSWORD through the approved transient secret mechanism, never through command arguments, a checked-in file or an issue. Set SIGNER_KEYSTORE to the absolute file path. Do not run these commands against production keys during development.

```sh
./oenexa-node genesis sign --config ceremony.toml --keystore "$SIGNER_KEYSTORE"
```

The signer checks the canonical reconstruction and signs the ASCII text `ONXC-MAINNET-GENESIS-V1:` followed by the lowercase digest. It verifies its own signature and creates a detached binary file named `genesis.json.<signer-address>.sig`. Existing files are never overwritten. Collect only public artifacts. A missing, truncated, wrong-key or invalid signature blocks verification. Transfer signatures alongside the manifest to independently provisioned verification hosts.

```sh
./oenexa-node config validate --config ceremony.toml
./oenexa-node genesis verify --config ceremony.toml
./oenexa-node genesis proofs --config ceremony.toml > reserve-proofs.json
```

Check exit status before accepting any output. Compare the digest, genesis hash, state root, validator count and signer count. The proof report contains decimal string balances and hex sibling paths keyed by reserve address. Verify against the independently approved root with [VerifyProof](../internal/mpt/mpt_proof_backend.go) using the zero-nonce account encoding, balance in nano units and zero code and storage hashes. Check the [command test](../cmd/node/genesis_cmd_test.go) for a complete executable example.

| Purpose | ONXC | Nano units |
| --- | ---: | ---: |
| Treasury | 5,000,000 | 5,000,000,000,000,000 |
| Liquidity reserve | 3,000,000 | 3,000,000,000,000,000 |
| Staking bootstrap | 2,000,000 | 2,000,000,000,000,000 |
| Total | 10,000,000 | 10,000,000,000,000,000 |

These proofs establish inclusion at the reconstructed genesis root only. Verify control separately by an approved custody ceremony. Do not infer live balances, circulating supply, vesting, permission to trade or reserve spending authority.

## 5. Rehearse startup and recovery

1. Use isolated hosts, fresh storage and non-signing observers first. Keep public routes and production peers disconnected. Compare the public evidence with block zero and the three balances from each host. Check the `mainnet_genesis_verified` event and require successful readiness and peer agreement separately.
2. Restart from the same paired stores. Both must carry the same manifest digest. Changing a non-proposer's position can leave the block hash unchanged, so compare the digest as well. A mainnet validator needs an existing encrypted wallet whose public identity is in the approved roster. Use no duplicate signers.
3. Exercise wrong-network, missing-signature, changed-roster, wrong-state and interrupted-initialization failures using [recovery tests](../internal/node/genesis_recovery_test.go). A partial first boot can leave nonempty stores without a tip. Preserve and quarantine both stores. Use fresh directories only for a confirmed disposable rehearsal.
4. Escalate every unexpected rejection. Check the stage, digest and public evidence. Do not log wallet material. Keep the candidate stopped until the mismatch is resolved. Restore only independently verified, matching backups and preserve the latest validator high-water mark. Never roll back finalized funds or start the old unsigned binary against a signed store.
5. Before any live launch, record the candidate SHA, binary digest, manifest digest, roster digest, approvals, independent proof checks, recovery report, reviewers and UTC decision. Obtain external clearance before publishing. Any material change restarts review.

## 6. Reproduce the engineering checks

```sh
export GOWORK=off
go test -mod=readonly -count=1 -cover ./internal/genesis
go test -mod=readonly -count=1 ./cmd/node ./internal/core ./internal/node
go test -mod=readonly -count=1 -timeout=5m ./...
CGO_ENABLED=1 go test -mod=readonly -race -p 1 -count=1 -timeout=5m ./...
```

Run the remaining identity, security, fuzz, chaos and deployment checks in the [change guide](NODE_CHANGE_GUIDE.md). Keep the ceremony artifacts outside the source checkout. Record external gates separately from automated test results.
