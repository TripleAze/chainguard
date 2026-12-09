#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
test_dir="$(mktemp -d)"
trap 'rm -rf "$test_dir"' EXIT
fake_chaincheck="$test_dir/fake-chaincheck"
cat > "$fake_chaincheck" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
printf '%s' "${FAKE_RESPONSE:-}"
exit "${FAKE_EXIT:-0}"
FAKE
chmod +x "$fake_chaincheck"

run_verifier() {
	local response="$1" exit_code="$2"
	env \
		CHAINCHECK_BIN="$fake_chaincheck" \
		BACKEND_IMAGE=ghcr.io/example/backend \
		BACKEND_DIGEST=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
		FRONTEND_IMAGE=ghcr.io/example/frontend \
		FRONTEND_DIGEST=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb \
		CHAINCHECK_CERT_IDENTITY=expected-identity \
		CHAINCHECK_CERT_OIDC_ISSUER=https://token.actions.githubusercontent.com \
		CHAINCHECK_REPORT_DIR="$test_dir/reports/${RANDOM}_${RANDOM}" \
		FAKE_RESPONSE="$response" \
		FAKE_EXIT="$exit_code" \
		bash "$repo_root/scripts/verify_dashboard_images.sh"
}

expect_pass() {
	local name="$1" response="$2" exit_code="$3"
	if run_verifier "$response" "$exit_code" >/dev/null 2>&1; then
		printf 'PASS: %s\n' "$name"
	else
		printf 'FAIL: %s unexpectedly failed\n' "$name" >&2
		exit 1
	fi
}

expect_fail() {
	local name="$1" response="$2" exit_code="$3"
	if run_verifier "$response" "$exit_code" >/dev/null 2>&1; then
		printf 'FAIL: %s unexpectedly passed\n' "$name" >&2
		exit 1
	fi
	printf 'PASS: %s\n' "$name"
}

expect_pass 'one valid PASS object' '{"passed":true,"overall":"PASS"}' 0
expect_fail 'FAIL object with exit code zero' '{"passed":false,"overall":"FAIL"}' 0
expect_fail 'nonzero verifier exit code' '{"passed":true,"overall":"PASS"}' 7
expect_fail 'multiple objects: FAIL then PASS' $'{"passed":false,"overall":"FAIL"}\n{"passed":true,"overall":"PASS"}' 0
expect_fail 'multiple objects: PASS then FAIL' $'{"passed":true,"overall":"PASS"}\n{"passed":false,"overall":"FAIL"}' 0
expect_fail 'empty output' '' 0
expect_fail 'malformed JSON' '{not-json}' 0
expect_fail 'missing passed field' '{"overall":"PASS"}' 0
expect_fail 'missing overall field' '{"passed":true}' 0
expect_fail 'incorrect field types' '{"passed":"true","overall":1}' 0
expect_fail 'non-object JSON' '[{"passed":true,"overall":"PASS"}]' 0

echo 'PASS: Chaincheck JSON is single-document and fail-closed'
