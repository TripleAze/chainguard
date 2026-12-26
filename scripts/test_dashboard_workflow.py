#!/usr/bin/env python3
"""Static policy checks for candidate and production dashboard workflow paths."""
from pathlib import Path
import re
import sys

import yaml


def require(condition: bool, message: str) -> None:
    if not condition:
        sys.exit(f"FAIL: {message}")


root = Path(__file__).resolve().parents[1]
workflow_path = root / ".github/workflows/build-dashboard.yml"
workflow_text = workflow_path.read_text()
frontend_dockerfile = (root / "dashboard/frontend/Dockerfile").read_text()
workflow = yaml.safe_load(workflow_text)
jobs = workflow["jobs"]
validate = jobs["validate-pr"]
candidate = jobs["candidate"]
release = jobs["release"]
notify = jobs["notify"]
validate_steps = validate["steps"]
candidate_steps = candidate["steps"]
release_steps = release["steps"]
candidate_runs = "\n".join(step.get("run", "") for step in candidate_steps)
candidate_text = "\n".join(str(step) for step in candidate_steps)
release_text = "\n".join(str(step) for step in release_steps)

require(workflow.get("permissions") == {}, "workflow default permissions must be none")
require(validate.get("if") == "github.event_name == 'pull_request'", "PR validation must be isolated to pull_request events")
require(validate.get("permissions") == {"contents": "read"}, "PR validation must have read-only repository permission")
require(not re.search(r"packages:\s*write|id-token:\s*write|attestations:\s*write", str(validate), re.I), "PR validation must not have publishing or signing permissions")
require("secrets." not in str(validate), "PR validation must not receive secrets")
validate_builds = [step for step in validate_steps if step.get("uses", "").startswith("docker/build-push-action@")]
require(len(validate_builds) == 2, "PR validation must build backend and frontend")
require(all(step.get("with", {}).get("push") is False for step in validate_builds), "both PR image builds must set push: false")

require(candidate["if"] == "(github.event_name == 'push' && github.ref == 'refs/heads/main') || (github.event_name == 'workflow_dispatch' && github.ref == 'refs/heads/main')", "candidate publishing must only run for trusted main pushes or dispatches")
require(candidate["permissions"] == {"contents": "read", "packages": "write", "id-token": "write", "attestations": "write"}, "candidate permissions must be scoped to publishing/signing needs")
require('CMD ["server.js"]' in frontend_dockerfile and 'CMD ["node", "server.js"]' not in frontend_dockerfile, "Chainguard Node entrypoint must receive server.js directly, without a duplicate node argument")
require("HOSTNAME=0.0.0.0" in frontend_dockerfile, "standalone Next.js server must listen on all container interfaces")
candidate_builds = [step for step in candidate_steps if step.get("uses", "").startswith("docker/build-push-action@")]
require(len(candidate_builds) == 2, "candidate must build backend and frontend")
for step in candidate_builds:
    require(step["with"]["platforms"] == "${{ env.PLATFORMS }}", f"{step['name']} must target configured architectures")
    require(step["with"]["push"] == "${{ github.event_name != 'pull_request' }}", "candidate publishing build must retain PR push protection")
    require("candidate-${{ github.run_id }}-${{ github.run_attempt }}" in step["with"]["tags"], "candidate tag must be unique across retries")
    require(":main" not in step["with"]["tags"], "candidate build must not publish the mutable main tag")
require(workflow["env"]["PLATFORMS"] == "linux/amd64,linux/arm64", "both target platforms must be configured")

notify_condition = str(notify.get("if", ""))
require("github.event_name != 'pull_request'" in notify_condition, "notification must skip pull request events")
require("github.ref == 'refs/heads/main'" in notify_condition, "notification secrets must only be used for trusted main runs")
require(notify.get("permissions") == {}, "notification job must have no unnecessary GITHUB_TOKEN permissions")
require(notify.get("environment", {}).get("name") == "dashboard-notifications", "notification secrets must be isolated in the notifications environment")

extract = next((step for step in candidate_steps if step.get("id") == "platform-digests"), None)
extract_run = extract.get("run", "") if extract else ""
require("imagetools inspect --raw" in extract_run, "child digests must be extracted from pushed OCI indexes")
require('image_var="${upper}_IMAGE"' in extract_run and 'image="${!image_var}"' in extract_run, "image environment lookup must use a variable-name indirection")
require('digest_var="${upper}_DIGEST"' in extract_run and 'index_digest="${!digest_var}"' in extract_run, "index digest environment lookup must use a variable-name indirection")
require("${!upper}_IMAGE" not in workflow_text and "${!upper}_DIGEST" not in workflow_text, "invalid indirect expansion must not recur")
for arch in ("amd64", "arm64"):
    require(arch in extract_run, f"child digest extraction must validate linux/{arch}")
require("Expected exactly one" in extract_run, "child digest extraction must reject missing or duplicate descriptors")

smoke = next((step for step in candidate_steps if "Smoke test frontend AMD64 and ARM64" in step.get("name", "")), None)
smoke_run = smoke.get("run", "") if smoke else ""
require(smoke is not None and smoke.get("if") == "github.event_name != 'pull_request'", "candidate frontend smoke test must run only for publishing candidate builds")
require(smoke.get("env", {}).get("FRONTEND_IMAGE") == "${{ steps.image-refs.outputs.frontend }}", "frontend smoke test must use the candidate repository")
require(smoke.get("env", {}).get("FRONTEND_CHILD_AMD64") == "${{ steps.platform-digests.outputs.frontend_amd64 }}" and smoke.get("env", {}).get("FRONTEND_CHILD_ARM64") == "${{ steps.platform-digests.outputs.frontend_arm64 }}", "frontend smoke test must use child digests from the just-built OCI index")
require("--pull=always" in smoke_run and 'child_ref="${FRONTEND_IMAGE}@${child_digest}"' in smoke_run, "frontend smoke test must pull immutable child digests and avoid cached or mutable tags")
require('docker run --platform "$platform"' in smoke_run and 'for arch in amd64 arm64' in smoke_run, "frontend smoke test must run both target architectures")
require("process.getuid()" in smoke_run and '"$uid" -eq 0' in smoke_run, "frontend smoke test must fail if the application runs as root")
require("http_ready=false" in smoke_run and "for attempt in {1..30}" in smoke_run and "sleep 2" in smoke_run and 'http://127.0.0.1:${host_port}/' in smoke_run, "frontend smoke test must poll up to 30 times at two-second intervals")
require("if curl --connect-timeout" in smoke_run and "http_ready=true" in smoke_run, "frontend smoke test must retry all unsuccessful HTTP responses, including connection resets")
require("docker inspect --format '{{.State.Running}}' \"$container_id\"" in smoke_run and "grep -qx true" in smoke_run, "frontend smoke test must check container liveness between HTTP attempts")
require("exited before becoming HTTP-ready" in smoke_run and "exited during HTTP readiness checks" in smoke_run, "frontend smoke test must fail immediately if the container exits")
require("docker logs \"$container_id\" >&2 || true" in smoke_run and "after 30 attempts" in smoke_run, "frontend smoke test must print logs and fail closed after exhausting readiness attempts")
require('docker image inspect --format' in smoke_run and '!= "$platform"' in smoke_run, "frontend smoke test must confirm the pulled child image architecture")
require(candidate_steps.index(smoke) > candidate_steps.index(extract), "frontend smoke test must follow child digest extraction")

scan = next((step for step in candidate_steps if step.get("id") == "scan"), None)
scan_run = scan.get("run", "") if scan else ""
require('arch="${platform##*/}"' in scan_run and 'child_var="${upper}_CHILD_${arch^^}"' in scan_run, "architecture conversion must map linux/amd64 and linux/arm64 to uppercase environment suffixes")
for arch in ("amd64", "arm64"):
    require(f"linux/{arch}" in scan_run, f"scan loop must retain linux/{arch}")
require("SPDX SBOM" in scan_run and '(.matches | type == "array")' in scan_run, "missing or malformed SBOM and Grype reports must fail closed")
require("scan_status" in scan_run and '"$scan_status" -ne 2' in scan_run, "Grype findings exit status 2 must remain distinct from scanner errors")

attest = next((step for step in candidate_steps if "Sign both image index" in step.get("name", "")), None)
attest_run = attest.get("run", "") if attest else ""
require('cosign sign --yes "$image"' in attest_run, "combined indexes must be signed")
require('--predicate "${report}-sbom.platform.spdx.json" --type spdxjson "$child_ref"' in attest_run, "SBOM must be attested to each child digest")
require('vuln_predicate_type="https://github.com/TripleAze/chainguard/attestations/grype-platform/v1"' in attest_run, "Grype platform evidence must use the versioned custom predicate type")
require('--predicate "${report}-vuln-predicate.json" --type "$vuln_predicate_type" "$child_ref"' in attest_run, "Grype evidence must be attached to each child digest without Cosign vuln-schema field loss")
require("cosign verify-attestation" in attest_run and "--certificate-identity \"$signer_identity\"" in attest_run and "--certificate-oidc-issuer \"$oidc_issuer\"" in attest_run, "each published platform predicate must be read back with trusted signer verification")
require('select(.platform.os == "linux" and .platform.architecture == $arch)' in attest_run, "published signed predicate must retain the expected architecture")
vuln_source = (root / "chaincheck/internal/verify/vuln.go").read_text()
require('const vulnPredicateType = "https://github.com/TripleAze/chainguard/attestations/grype-platform/v1"' in vuln_source, "Chaincheck and the publisher must agree on the signed Grype predicate type")
provenance = [step for step in candidate_steps if step.get("uses", "").startswith("actions/attest-build-provenance@")]
require(len(provenance) == 2 and all("outputs.digest" in step.get("with", {}).get("subject-digest", "") for step in provenance), "SLSA provenance must use index digests")

verification = next((step for step in candidate_steps if "Verify both immutable image indexes" in step.get("name", "")), None)
require(verification and "scripts/verify_dashboard_images.sh" in verification.get("run", ""), "candidate must run Chaincheck against both immutable indexes")
wrapper = (root / "scripts/verify_dashboard_images.sh").read_text()
require("--fail-on critical" in wrapper, "Chaincheck must retain critical vulnerability gate")
for invariant in ("length == 1", 'type == "object"', ".passed == true", '.overall == "PASS"'):
    require(invariant in wrapper, f"verifier must enforce {invariant}")
require("verifier_status" in wrapper and "exit 1" in wrapper, "nonzero Chaincheck status must fail the candidate job")

release_promote = next((step for step in release_steps if "Promote Chaincheck-verified" in step.get("name", "")), None)
release_run = release_promote.get("run", "") if release_promote else ""
require('image_var="${upper}_IMAGE"' in release_run and 'image="${!image_var}"' in release_run, "release image lookup must avoid invalid indirect expansion")
require('digest_var="${upper}_DIGEST"' in release_run and 'digest="${!digest_var}"' in release_run, "release digest lookup must avoid invalid indirect expansion")

verified_step = next((step for step in candidate_steps if step.get("id") == "verified-candidate"), None)
require(verified_step is not None, "candidate must have a post-verification output step")
require(verified_step.get("if", "").startswith("success()"), "candidate outputs must only be assigned after verification success")
require(verification is not None and candidate_steps.index(verified_step) > candidate_steps.index(verification), "candidate output assignment must follow both Chaincheck checks")
verified_run = verified_step.get("run", "")
output_blocks = re.findall(r"\{\s*(.*?)\s*\}\s*>>\s*\"\$GITHUB_OUTPUT\"", verified_run, re.S)
require(len(output_blocks) == 1, "verified-candidate must write outputs to GITHUB_OUTPUT")
github_output_block = output_blocks[0]
for key, value in candidate["outputs"].items():
    require(value.startswith("${{ steps.verified-candidate.outputs."), f"job output {key} must be success-gated")
    output_name = value.removeprefix("${{ steps.verified-candidate.outputs.").removesuffix(" }}")
    require(f'echo "{output_name}=' in github_output_block, f"verified-candidate must write {output_name} to GITHUB_OUTPUT")
require(any(step.get("name") == "Upload verified candidate digests" and step.get("if", "").startswith("success()") for step in candidate_steps), "candidate digest artifact must be success-gated")

dispatch = workflow_text.split("  workflow_dispatch:", 1)[1].split("\nenv:", 1)[0]
require("release_to_production" in dispatch and "default: false" in dispatch, "release input must default to false")
release_condition = str(release.get("if", ""))
require(release.get("needs") == "candidate", "release must depend on successful candidate completion")
require("github.event_name == 'workflow_dispatch'" in release_condition and "inputs.release_to_production == true" in release_condition and "github.ref == 'refs/heads/main'" in release_condition, "production gate must require manual dispatch, true input, and main")
require(release.get("environment", {}).get("name") == "dashboard-production", "release must reference dashboard-production environment")
require(release.get("permissions") == {"contents": "write", "packages": "write"}, "release write permissions must remain job-scoped")
require(not any(step.get("uses", "").startswith("docker/build-push-action@") for step in release_steps), "production must not rebuild images")
promote = next((step for step in release_steps if "Promote Chaincheck-verified" in step.get("name", "")), None)
promote_run = promote.get("run", "") if promote else ""
require('"${image}@${digest}"' in promote_run, "promotion source must be the immutable candidate index digest")
require("needs.candidate.outputs.backend_index_digest" in release_text and "needs.candidate.outputs.frontend_index_digest" in release_text, "release must consume exact success-gated candidate index digests")
require("candidate-" not in promote_run and "docker buildx imagetools inspect --raw \"$tag\"" in promote_run, "release must verify promoted tag but not resolve a candidate source tag")
require("deploy/dashboard-backend.yml" in release_text and "deploy/dashboard-frontend.yml" in release_text, "only release path may update manifests")
require("${{ needs.candidate.outputs.backend_image }}@${{ needs.candidate.outputs.backend_index_digest }}" in release_text and "${{ needs.candidate.outputs.frontend_image }}@${{ needs.candidate.outputs.frontend_index_digest }}" in release_text, "manifest image references must be immutable candidate indexes")
require("git push" in release_text and "git commit" in release_text, "manifest commit belongs only to release path")
require(not re.search(r"\b(?:kubectl|helm|argocd|flux)\b", candidate_text + release_text, re.I), "workflow must not invoke cluster deployment tools")

print("PASS: PR isolation, candidate gating, verification, notification, and production policy checks")
