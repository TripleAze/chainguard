#!/usr/bin/env bash
# Exact-digest promotion helpers. No cluster or repository write operations.
set -euo pipefail

valid_digest() { local digest="$1"; [[ "$digest" =~ ^sha256:[a-f0-9]{64}$ ]]; }
valid_arch() { local arch="$1"; [[ "$arch" == amd64 || "$arch" == arm64 ]]; }

child_digests() {
  # Ignore BuildKit's unknown/unknown attestations; reject missing, duplicate,
  # extra runnable platforms and duplicate child subjects.
  jq -er '
    [.manifests[] | select(.platform.os != "unknown" or .platform.architecture != "unknown")]
    | select(length == 2 and (map(.platform.os) | all(. == "linux"))
      and (map(.platform.architecture) | sort == ["amd64", "arm64"])
      and (map(.digest) | unique | length == 2)
      and all(.[]; .digest | test("^sha256:[a-f0-9]{64}$")))
    | sort_by(.platform.architecture)[] | "\(.platform.architecture)=\(.digest)"'
}

smoke() (
  valid_arch "$ARCH"
  platform="linux/$ARCH"
  [[ "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$IMAGE")" == "$platform" ]]
  container=$(docker run --platform "$platform" --detach -p 127.0.0.1::8080 "$IMAGE")
  trap 'docker rm -f "$container" >/dev/null 2>&1 || true' EXIT
  port=$(docker port "$container" 8080/tcp | awk -F: 'END {print $NF}')
  [[ "$port" =~ ^[0-9]+$ ]]
  for attempt in {1..30}; do
    if curl --fail --silent --connect-timeout 2 --max-time 5 "http://127.0.0.1:$port/" >/dev/null; then
      echo "PASS: $platform calendar serves HTTP"
      exit 0
    fi
    [[ "$(docker inspect --format '{{.State.Running}}' "$container")" == true ]] || break
    sleep 2
  done
  docker logs "$container" >&2 || true
  echo "Calendar failed HTTP readiness on $platform" >&2
  exit 1
)

attest() {
  valid_digest "$DIGEST"
  valid_digest "$AMD64"
  valid_digest "$ARM64"
  [[ "$AMD64" != "$ARM64" ]]
  for arch in amd64 arm64; do
    if [[ "$arch" == amd64 ]]; then child=$AMD64; else child=$ARM64; fi
    sbom="sbom-$arch/platform-sbom.spdx.json"
    scan="scan-$arch"
    jq -e --arg platform "linux/$arch" '[.annotations[]? | select(.comment == ("chaincheck.platform=" + $platform))] | length == 1' "$sbom" >/dev/null
    jq -e '(.matches | type == "array") and all(.matches[]; (.vulnerability.severity | type == "string") and ((.vulnerability.severity | ascii_upcase) != "CRITICAL"))' "$scan/grype-results.json" >/dev/null
    version=$(jq -er '.version | select(type == "string" and length > 0)' "$scan/grype-version.json")
    db_update=$(jq -r '.built // "unknown"' "$scan/grype-db.json")
    db_version=$(jq -r '.schemaVersion // "unknown" | tostring' "$scan/grype-db.json")
    started=$(cat "$scan/scan-start.txt")
    finished=$(cat "$scan/scan-finish.txt")
    jq --arg uri "https://github.com/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID" \
      --arg id "$GITHUB_RUN_ID" --arg builder "$GITHUB_WORKFLOW" \
      --arg version "$version" --arg db_update "$db_update" --arg db_version "$db_version" \
      --arg started "$started" --arg finished "$finished" --arg arch "$arch" \
      '{invocation:{uri:$uri,event_id:$id,"builder.id":$builder},scanner:{uri:"https://github.com/anchore/grype",version:$version,db:{lastUpdate:$db_update,version:$db_version},result:[.matches[] | {vulnerability:{id:.vulnerability.id,severity:.vulnerability.severity,references:(.vulnerability.urls // []),dataSource:(.vulnerability.dataSource // "")},artifact:{name:.artifact.name,version:.artifact.version,type:.artifact.type,location:(.artifact.locations[0].path // "")}}]},metadata:{scanStartedOn:$started,scanFinishedOn:$finished},platform:{os:"linux",architecture:$arch}}' \
      "$scan/grype-results.json" > "$scan/vuln-predicate.json"
  done
  cosign sign --yes "$IMAGE@$DIGEST"
  for arch in amd64 arm64; do
    if [[ "$arch" == amd64 ]]; then child=$AMD64; else child=$ARM64; fi
    cosign attest --yes --predicate "sbom-$arch/platform-sbom.spdx.json" --type spdxjson "$IMAGE@$child"
    cosign attest --yes --predicate "scan-$arch/vuln-predicate.json" --type 'https://github.com/TripleAze/chainguard/attestations/grype-platform/v1' "$IMAGE@$child"
  done
}

verify() {
  valid_digest "$DIGEST"
  "$CHAINCHECK_BIN" inspect "$IMAGE@$DIGEST" --cert-identity "$SIGNER" \
    --cert-oidc-issuer https://token.actions.githubusercontent.com --fail-on critical --output json > chaincheck-report.json
  # Require an unambiguous PASS with both subjects mapped consistently; do
  # not treat a legacy single-platform release verifier as sufficient.
  jq -es --arg digest "$DIGEST" '
    length == 1 and (.[0] | .digest == $digest and .overall == "PASS" and .passed == true
      and .signature.passed == true and .provenance.passed == true
      and .sbom.passed == true and .vuln_scan.passed == true
      and (.vuln_scan.summary.critical == 0)
      and ([.sbom.platforms[].platform] | sort == ["linux/amd64","linux/arm64"])
      and ([.vuln_scan.platforms[].platform] | sort == ["linux/amd64","linux/arm64"])
      and (all(.sbom.platforms[]; .passed == true and (.digest | test("^sha256:[a-f0-9]{64}$"))))
      and (all(.vuln_scan.platforms[]; .passed == true and (.digest | test("^sha256:[a-f0-9]{64}$"))))
      and ((.sbom.platforms | map({platform,digest}) | sort_by(.platform)) == (.vuln_scan.platforms | map({platform,digest}) | sort_by(.platform)))
      and ([.sbom.platforms[].digest] | unique | length == 2))' chaincheck-report.json >/dev/null
}

case "${1:-}" in
  children) child_digests ;;
  smoke) smoke ;;
  resolve-and-smoke)
    valid_digest "$DIGEST"
    docker buildx imagetools inspect --raw "$IMAGE@$DIGEST" > calendar-index.json
    children=$(child_digests < calendar-index.json)
    while IFS='=' read -r arch digest; do
      valid_arch "$arch"
      valid_digest "$digest"
      ref="$IMAGE@$digest"
      docker pull --platform "linux/$arch" "$ref"
      ARCH="$arch" IMAGE="$ref" smoke
    done <<< "$children"
    printf '%s\n' "$children" >> "$GITHUB_OUTPUT"
    ;;
  attest) attest ;;
  verify) verify ;;
  *) echo 'Expected children, smoke, resolve-and-smoke, attest or verify' >&2; exit 2 ;;
esac
