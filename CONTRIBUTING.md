# Contributing to oenexa-node

## Branching & Verification Workflow

1. Branch from `main` using descriptive names (`feat/<topic>` or `fix/<topic>`).
2. Follow Conventional Commits (`type(scope): summary`).
3. Keep builds/tests CGO-isolated when a parent `go.work` exists (`GOWORK=off`).
4. Run all verification checks before opening a PR (matching [`.github/workflows/ci.yml`](.github/workflows/ci.yml)):
   ```bash
   export GOWORK=off
   go vet -mod=readonly ./...
   golangci-lint run ./...
   gosec -exclude-dir=deploy/extractions ./...
   go test -mod=readonly -count=1 ./...
   (cd deploy/extractions/oenexa-identity && go test -mod=readonly -count=1 ./...)
   ```
5. Follow the pull request template in [`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md).
