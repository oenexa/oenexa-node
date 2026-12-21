# Deployment Guide: `oenexa-node`

## Deployment Models

1. **Docker Compose (Standalone / Production):**
   - Local/devnet standalone node (+ optional Prometheus/Grafana monitoring profiles): [`docker-compose.yml`](../docker-compose.yml)
   - Hardened production stack (`ghcr.io/oenexa/oenexa-node:latest`, Caddy TLS proxy, Prometheus, Grafana): [`docker-compose.prod.yml`](../docker-compose.prod.yml)
2. **Kubernetes (`deploy/`):**
   - Base manifests: [`deploy/base/kustomization.yaml`](../deploy/base/kustomization.yaml)
   - Staging overlay (`staging-oenexa-node`, namespace `oenexa-staging`): [`deploy/overlays/staging/kustomization.yaml`](../deploy/overlays/staging/kustomization.yaml)
   - Production overlay (`prod-oenexa-node`, namespace `oenexa-production`): [`deploy/overlays/production/kustomization.yaml`](../deploy/overlays/production/kustomization.yaml)
3. **Bare-Metal `systemd` / Scaleway Cloud:**
   - Systemd unit: [`configs/oenexa-node.service`](../configs/oenexa-node.service)
   - Scaleway provisioning: [`scaleway-cloud-init.yaml`](../scaleway-cloud-init.yaml) and [`scaleway-deploy.sh`](../scaleway-deploy.sh) (see [`docs/SCALEWAY_DEPLOYMENT_GUIDE.md`](SCALEWAY_DEPLOYMENT_GUIDE.md)).

## Continuous Integration & Delivery Process

1. Pull requests and pushes to `main` run [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) on `ubuntu-latest`: static builds (`CGO_ENABLED=0`), `go vet`, `golangci-lint`, `gosec`, `govulncheck`, race-enabled `go test -race`, fuzz smoke tests, SRP `< 385`-line verification, and submodule tests.
2. On `main`, the multi-arch container image is built from [`Dockerfile`](../Dockerfile) (`scratch`, non-root UID `65532`) and pushed to `ghcr.io/oenexa/oenexa-node`.
3. Optional target-server deployments remain gated by repository configuration (`vars.ENABLE_VPS_DEPLOY == 'true'` and `secrets.SERVER_SSH_KEY`), and operators verify `/livez`, `/readyz`, and `/metrics` after rollout.

See [`docs/OPERATOR_GUIDE.md`](OPERATOR_GUIDE.md) and [`docs/RELEASE_CHECKLIST.md`](RELEASE_CHECKLIST.md) for backup, upgrade, and rollback procedures.
