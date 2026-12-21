# Contributing to `oenexa-node`

## Branching & Verification Workflow

1. Branch from `main` using descriptive names (`feat/<topic>` or `fix/<topic>`).
2. Follow Conventional Commits (`type(scope): summary`).
3. Keep all `.go` source and test files under `385` lines (`< 385`, Single Responsibility rule), with zero hardcoded secrets and zero cross-repo build contexts.
4. Keep builds/tests workspace-isolated when a parent `go.work` exists (`GOWORK=off`).
5. Run all verification checks before opening a PR (matching [`.github/workflows/ci.yml`](../.github/workflows/ci.yml)):
   ```bash
   export GOWORK=off CGO_ENABLED=0
   go mod verify
   go build -mod=readonly -trimpath ./...
   go vet -mod=readonly ./...
   golangci-lint run ./...
   gosec -exclude-dir=deploy/extractions ./...
   govulncheck ./...
   go test -mod=readonly -count=1 ./...
   (cd deploy/extractions/oenexa-identity && go test -mod=readonly -count=1 ./...)
   ```
   On Linux/CGO hosts, also run `CGO_ENABLED=1 go test -mod=readonly -race -count=1 ./...`.
6. Follow the pull request template in [`.github/PULL_REQUEST_TEMPLATE.md`](../.github/PULL_REQUEST_TEMPLATE.md).
