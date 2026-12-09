# Repository guidance for Codex and other agents

## Project map and sources of truth

ChainGuard contains a Go supply-chain verification CLI, a Go/PostgreSQL dashboard backend, a Next.js dashboard frontend, Kubernetes manifests, admission policies, and GitHub Actions workflows.

- `chaincheck/` — Go CLI that verifies image signatures, per-platform SBOM and Grype evidence, provenance, and vulnerability results.
- `dashboard/backend/` — Go API and PostgreSQL migrations.
- `dashboard/frontend/` — Next.js application. Also read `dashboard/frontend/AGENTS.md` before frontend changes; it requires consulting the installed Next.js documentation for version-specific behavior.
- `.github/workflows/build-dashboard.yml` — authoritative candidate and production-promotion workflow.
- `deploy/`, `argocd/`, and `policy/kyverno/` — desired Kubernetes/GitOps/admission configuration, not proof that a cluster is installed or running.
- `docs/architecture.md` — architecture rationale and historical design decisions.
- `docs/PROJECT_CONTEXT.md` — concise, dated snapshot of verified project status and current blockers.

Use the workflow and current source code to establish pipeline behavior. Treat older README and architecture descriptions of deployment state, image platforms, and release automation as historical where they conflict with the current workflow or `docs/PROJECT_CONTEXT.md`.

## Development workflow

Inspect relevant code, tests, and applicable `AGENTS.md` files before editing. Keep changes focused, preserve application behavior, and add or update tests for security-sensitive changes.

Run checks relevant to the changed area and report exact commands and results. Common checks are `cd chaincheck && go test ./...`, `cd dashboard/backend && go test ./...`, `cd dashboard/frontend && npm ci && npm run lint && npx tsc --noEmit && npm run build`, `python3 scripts/test_dashboard_workflow.py`, `bash scripts/test_dashboard_verification.sh`, and `git diff --check`.

Use a disposable local PostgreSQL instance for database integration tests. Never point tests at unrelated or shared databases. Do not report a test, image scan, registry verification, or deployment as successful unless it was actually run and its result inspected.

## Multi-platform supply-chain requirements

Dashboard backend and frontend images must support both `linux/amd64` and `linux/arm64` under the same GHCR repository and tag. Preserve these evidence relationships:

- SBOM and Grype evidence is generated for each architecture and attached to that child-manifest digest.
- Signed platform metadata must match the child manifest and be present in the signed predicate/evidence Chaincheck reads.
- Chaincheck resolves the inspected OCI index and requires exactly one valid evidence record for each required platform, bound to that platform's child digest.
- The multi-platform index is signed and has SLSA provenance. Chaincheck verifies the index-level signature and provenance as well as child-level evidence.
- The trusted signer identity and OIDC issuer must remain constrained to the expected dashboard workflow identity.

Keep verification fail-closed. Missing, malformed, duplicated, unexpected, mismatched, or unverifiable evidence; an incomplete architecture scan; scanner errors; or a Chaincheck failure must block candidate verification. Do not weaken the critical-CVE gate, ignore findings, or treat a missing report as a clean scan to make a workflow pass. Report high and medium findings even when they do not trip the current critical-only publication gate.

Use immutable image digests for verification and production manifests. Candidate tags are temporary identifiers, not deployment references.

## Candidate, production, and deployment safety

The candidate path runs for trusted pushes to `main` and manual runs on `main`; pull-request image builds do not publish. Candidate tags include the workflow run ID and attempt number. A candidate run may publish uniquely tagged candidate images and attestations for verification, but it must not promote release tags, edit `deploy/`, commit or push repository changes, or invoke cluster deployment tools.

Production promotion is a separate manual `workflow_dispatch` path on `main`, requires `release_to_production: true`, and depends on successful candidate verification. It uses the exact verified candidate index digests and references the GitHub Environment `dashboard-production`. Before relying on an approval pause, verify in repository settings that this environment has required reviewers configured; the YAML environment reference alone does not enforce reviewer approval. Production manifests are changed only by this approved release path and must use immutable index digests.

Argo CD is not installed on the Jetson target according to the latest verified project context. Do not infer that a repository Application manifest means Argo CD is running or that a deployment occurred. Do not deploy to the Jetson or another cluster unless the user explicitly requests and authorizes that work.

## KGIRS isolation

KGIRS infrastructure is separate and out of scope for ChainGuard work. Do not connect to, inspect, query, modify, or deploy to KGIRS databases, clusters, hosts, networks, or credentials. Use disposable local resources for tests. Do not switch Kubernetes contexts or reuse KGIRS connection settings.

## Secrets and sensitive data

Never read out, print, commit, or copy secret values, tokens, passwords, private keys, or populated environment files into documentation, logs, tests, or reports. Refer to configuration by variable name only when necessary. Do not add credentials to manifests or workflow source; use the existing secret and OIDC mechanisms.

## Updating project context

After a significant milestone, update `docs/PROJECT_CONTEXT.md` with the date, change, evidence actually observed (tests, run link, image digest or report), current deployment/approval state, unresolved risks, and next priority. Distinguish local changes from committed changes, published images, and deployed changes. Keep it concise, remove superseded status, and never record secret values or claim an unverified result.
