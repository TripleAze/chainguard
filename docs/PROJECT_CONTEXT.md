# ChainGuard Dashboard Project Context

**Status verified:** December 9, 2026

This file is the current operational snapshot for collaborators. Historical architecture decisions remain in [architecture.md](architecture.md); verify current workflow behavior against [build-dashboard.yml](../.github/workflows/build-dashboard.yml).

## Architecture

The dashboard consists of a Go API, PostgreSQL database and migrations, and a Next.js frontend. Chaincheck is the Go CLI used to inspect signed image evidence. Dashboard images are published to GHCR and must support `linux/amd64` and `linux/arm64`, including the NVIDIA Jetson Orin Nano ARM64 target.

The desired deployment configuration is represented in `deploy/`, `argocd/`, and `policy/kyverno/`. Repository configuration describes desired state; it does not establish that Argo CD or a cluster is installed or that a deployment has occurred.

## Verified implementation and pipeline status

- **Phase 1 — application security:** OAuth state, PKCE, production authorization, session, CORS/CSRF, frontend API URL, and migration-concurrency changes were implemented and locally validated. Do not infer a live production deployment from those local validations.
- **Phase 2 — supply-chain candidate:** GitHub Actions run [48300862722](https://github.com/TripleAze/chainguard/actions/runs/48300862722) succeeded on December 9, 2026. The candidate job completed Chaincheck verification for both immutable multi-platform image indexes and retained candidate digests.
- **Backend scan:** AMD64 and ARM64 reports had zero findings.
- **Frontend scan:** AMD64 and ARM64 each reported 42 HIGH and 2 MEDIUM matches, across 22 unique advisories, associated with `tar@7.5.24`. No CRITICAL findings were reported. The successful candidate result means the current critical-only gate and Chaincheck passed; it does not mean the frontend image is vulnerability-free.
- **Production promotion:** skipped for run 48300862722. No production release-tag promotion or manifest update occurred in that run.

The frontend index from that run was `sha256:f6286f4ca445dff634e550d0073b15cf99447856a96cfc056ad731644fb3bcaa`. It remains the previously built candidate image; local Dockerfile edits do not change its contents.

## Deployment and approval status

- Argo CD is **not installed on the Jetson** as of this status review. No Jetson deployment is recorded here.
- The workflow uses the GitHub Environment `dashboard-production` for the release path, but its repository protection settings and required reviewers have **not been verified**. Do not assume the environment enforces approval until those settings are checked.
- Candidate runs are separate from production promotion. Production promotion requires a manual dispatch on `main`, `release_to_production: true`, a successful candidate job, and the configured environment approval gate. Production manifests use immutable index digests.

## Next priority: frontend vulnerability remediation

The available SBOM evidence identifies the versioned `tar@7.5.24` copies under the runtime base image's global npm and node-gyp installations; `tar` is not a declared frontend lockfile dependency. A local, uncommitted change in `dashboard/frontend/Dockerfile` removes those unused tools from the final runtime stage while retaining them in the builder.

Frontend lint, TypeScript checking, and the Next.js production build passed locally. A Docker image build and fresh Grype scan were not run, so the remediation is **not yet confirmed in an image**. The next validation is a fresh candidate build and per-platform Grype scan. Do not claim the findings are eliminated until those reports are inspected. The current successful run predates this Dockerfile change.

## Documentation caveats

`README.md` and parts of `docs/architecture.md` still contain older EKS/Argo CD deployment descriptions, AMD64-only artifact details, automatic manifest-promotion descriptions, or the former built-in Cosign vulnerability predicate description. `README.md` also contains unresolved merge-conflict markers. Treat these as documentation debt, not evidence of the current pipeline or deployment state; preserve the valid design decisions around keyless signing, immutable digests, SBOMs, provenance, and admission verification.

## Context maintenance

After a significant implementation or release milestone, update this snapshot with the date and evidence actually observed. Record what is local, committed, published, and deployed separately; include remaining blockers and the next priority. Do not copy credentials or secret values into this file, and do not report a successful scan, verification, approval, or deployment without its result.
