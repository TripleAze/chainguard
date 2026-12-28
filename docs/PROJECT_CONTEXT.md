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

## Latest candidate validation

Candidate run [48353778759](https://github.com/TripleAze/chainguard/actions/runs/48353778759) built and pushed uniquely tagged candidate images, then failed in the frontend runtime smoke test. The AMD64 child passed platform and non-root UID checks, but the HTTP probe received `curl: (56) Recv failure: Connection reset by peer`. ARM64 was not smoke-tested. Syft, Grype, signing, provenance, and Chaincheck were skipped; production promotion was skipped. No release tag or deployment manifest was promoted by that run.

Local, uncommitted remediation sets `HOSTNAME=0.0.0.0` for the standalone Next.js server and updates the smoke test to retry HTTP failures for up to 30 attempts at two-second intervals, checking container liveness and printing logs on failure. Workflow policy tests, Chaincheck wrapper shell tests, YAML parsing, Bash syntax checks, and `git diff --check` passed locally. These changes have not yet been exercised against candidate images; do not claim the HTTP issue is resolved until the next candidate run passes on both architectures.

## Calendar GitOps pipeline update — December 28, 2026

- Obansa's [PR #2](https://github.com/TripleAze/chainguard/pull/2) removed environment-specific frontend URLs and [PR #3](https://github.com/TripleAze/chainguard/pull/3) fixed dashboard candidate outputs and added Cloudflare Tunnel manifests. Both are merged. Dashboard candidate [run 51954020624](https://github.com/TripleAze/chainguard/actions/runs/51954020624) passed; production promotion was skipped.
- Calendar [run 51954020913](https://github.com/TripleAze/chainguard/actions/runs/51954020913) built, scanned, signed and attested the image successfully; the manifest update failed with GH013 because the workflow pushed directly to protected main. Verification was skipped.
- Proposed fix: after the existing evidence gates and the offline GitOps test pass, the calendar CI opens a manifest-only PR on a run-specific branch. It refuses invalid digests and stale source, and skips an unchanged manifest. Human review and merge are separate; there is no auto-approval, auto-merge or protection bypass.
- The new Verify Calendar GitOps Manifest workflow checks the exact digest in the proposed manifest and reruns trust verification after merge to main; dashboard ingest is restricted to the merged push. The calendar build workflow does not trigger on a manifest-only merge. Argo CD, if installed and configured for this repository, independently reconciles main; trust verification is not evidence of a successful cluster rollout.
- **Repository setup to confirm before enabling:** allow GitHub Actions to create pull requests (Settings → Actions → General → Workflow permissions), require independent PR review and relevant verification checks in the main rules, and approve workflow runs for bot-created PRs when GitHub requests it. The bot never approves its own PR. See [GitHub token behavior](https://docs.github.com/en/actions/concepts/security/github_token). No repository rules or settings were changed by this fix.
- Offline dry run: seven tests using a temporary bare repository that rejects pushes to main and a stub PR CLI passed, including the exact digest proposal, no-op, invalid digest, stale source, manifest reader, arbitrary-path rejection and symlink rejection checks. SonarQube Cloud reported two new-code path-traversal findings (S8707); the helper now uses one fixed repository manifest instead of a caller-provided file path. The new Sonar analysis is pending. Existing dashboard workflow policy and verification-wrapper tests passed. No image was built, signed, promoted, published or deployed in the dry run. The live GitHub permission settings, registry verification, PR-triggered workflow and Argo CD sync still require confirmation. Calendar image is currently AMD64-only; do not assume it runs on the ARM64 Jetson.

## Deployment and approval status

- Argo CD is **not installed on the Jetson** as of this status review. No Jetson deployment is recorded here.
- The workflow uses the GitHub Environment `dashboard-production` for the release path, but its repository protection settings and required reviewers have **not been verified**. Do not assume the environment enforces approval until those settings are checked.
- Candidate runs are separate from production promotion. Production promotion requires a manual dispatch on `main`, `release_to_production: true`, a successful candidate job, and the configured environment approval gate. Production manifests use immutable index digests.

## Next priority: frontend vulnerability remediation

The available SBOM evidence identifies the versioned `tar@7.5.24` copies under the runtime base image's global npm and node-gyp installations; `tar` is not a declared frontend lockfile dependency. A local, uncommitted change in `dashboard/frontend/Dockerfile` removes those unused tools from the final runtime stage while retaining them in the builder.

Frontend lint and TypeScript checking passed locally; a fresh production build and Docker image build were not available in the restricted local environment. A fresh Grype scan has not passed, so the tar remediation is **not yet confirmed in an image**. The next validation is a fresh candidate build, successful AMD64/ARM64 runtime smoke tests, and per-platform Grype scans. Do not claim the findings are eliminated until those reports are inspected. The previous successful candidate run predates the Dockerfile cleanup.

## Documentation caveats

`README.md` and parts of `docs/architecture.md` still contain older EKS/Argo CD deployment descriptions, AMD64-only artifact details, automatic manifest-promotion descriptions, or the former built-in Cosign vulnerability predicate description. `README.md` also contains unresolved merge-conflict markers. Treat these as documentation debt, not evidence of the current pipeline or deployment state; preserve the valid design decisions around keyless signing, immutable digests, SBOMs, provenance, and admission verification.

## Context maintenance

After a significant implementation or release milestone, update this snapshot with the date and evidence actually observed. Record what is local, committed, published, and deployed separately; include remaining blockers and the next priority. Do not copy credentials or secret values into this file, and do not report a successful scan, verification, approval, or deployment without its result.

## 2026-12-28 — calendar multi-architecture follow-up

- PR #4 merged; main calendar CI [52374327614](https://github.com/TripleAze/chainguard/actions/runs/52374327614) passed and opened manifest-only PR #5. PR #5 merged; pre-merge and [post-merge manifest verification](https://github.com/TripleAze/chainguard/actions/runs/52392510443) passed using the older release CLI. The pinned calendar image remains AMD64-only; no live deployment is established. Abu reports Argo CD is not running on Jetson and saved one required independent approval in the main ruleset.
- This proposed fix builds AMD64 and ARM64 calendar candidates and smoke-tests both. PR validation builds/scans locally without publication. Main publishes a unique index, resolves both child manifests, scans each SBOM under the existing critical gate, signs the index, attaches child-specific SBOM and Grype predicates, and verifies with the current Chaincheck source before proposing a manifest-only PR. The independent human review remains required.
- The manifest verification workflow now reports on every PR; unrelated changes explicitly do not require registry verification. Manifest changes require both platforms and exact evidence, using source-built Chaincheck rather than the older release binary. Configure the required status check only after GitHub has reported it successfully.
- Offline checks cover duplicate/missing platforms, malformed digests, incomplete evidence, mismatched subjects, critical findings, failed verifier and prior protected-main GitOps flow. Docker is unavailable in this isolated environment; live registry attestations and both container runtime checks require GitHub Actions. No cluster action, Argo enablement, or direct main push. Keep Argo CD off until compatible candidate is verified and reviewed manifest merged.
- Follow-up validation: PR #6 [calendar CI](https://github.com/TripleAze/chainguard/actions/runs/52395590765) passed AMD64 and ARM64 build, HTTP smoke test, and Grype CVE scans; the [always-reporting manifest check](https://github.com/TripleAze/chainguard/actions/runs/52395589846) passed for this non-manifest PR. SonarCloud flagged mutable action tags and an unverified Grype installer in new code. The follow-up pins the calendar workflow actions to exact upstream commits (preserves the existing SLSA reusable-generator release tag), and downloads the same Grype v0.124.0 archive over HTTPS with the published SHA256 checked before extraction/installation. New CI/Sonar verification is required.
