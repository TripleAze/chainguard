#!/usr/bin/env bash
set -euo pipefail

: "${CHAINCHECK_BIN:?CHAINCHECK_BIN is required}"
: "${BACKEND_IMAGE:?BACKEND_IMAGE is required}"
: "${BACKEND_DIGEST:?BACKEND_DIGEST is required}"
: "${FRONTEND_IMAGE:?FRONTEND_IMAGE is required}"
: "${FRONTEND_DIGEST:?FRONTEND_DIGEST is required}"
: "${CHAINCHECK_CERT_IDENTITY:?CHAINCHECK_CERT_IDENTITY is required}"
: "${CHAINCHECK_CERT_OIDC_ISSUER:?CHAINCHECK_CERT_OIDC_ISSUER is required}"
CHAINCHECK_REPORT_DIR="${CHAINCHECK_REPORT_DIR:-.}"
mkdir -p "$CHAINCHECK_REPORT_DIR"

verification_failed=false
work_dir="$(mktemp -d)"
trap 'rm -rf "$work_dir"' EXIT

for name in backend frontend; do
	upper="$(printf '%s' "$name" | tr '[:lower:]' '[:upper:]')"
	image_var="${upper}_IMAGE"
	digest_var="${upper}_DIGEST"
	image="${!image_var}"
	digest="${!digest_var}"
	ref="${image}@${digest}"
	report="${CHAINCHECK_REPORT_DIR}/${name}-chaincheck.json"
	raw_output="${work_dir}/${name}.json"
	if "$CHAINCHECK_BIN" inspect "$ref" \
		--cert-identity "$CHAINCHECK_CERT_IDENTITY" \
		--cert-oidc-issuer "$CHAINCHECK_CERT_OIDC_ISSUER" \
		--fail-on critical --output json >"$raw_output"; then
		verifier_status=0
	else
		verifier_status=$?
	fi
	cp "$raw_output" "$report"
	if [ "$verifier_status" -ne 0 ]; then
		echo "::error title=Chaincheck verification failed::${ref} exited with status ${verifier_status}; see the saved report artifact."
		verification_failed=true
		continue
	fi
	if ! jq -e -s 'length == 1 and (.[0] | type == "object" and .passed == true and .overall == "PASS")' "$raw_output" >/dev/null 2>&1; then
		echo "::error title=Chaincheck verification failed::${ref} returned empty, malformed, ambiguous, or non-PASS JSON; see the saved report artifact."
		verification_failed=true
	fi
done

if [ "$verification_failed" = true ]; then
	echo "::error title=Candidate verification failed::One or more immutable image indexes failed Chaincheck. Candidate digests are not eligible for production promotion."
	exit 1
fi
