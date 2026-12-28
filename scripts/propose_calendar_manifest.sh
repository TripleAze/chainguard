#!/usr/bin/env bash
# Invoked only after the trusted main build has passed all evidence gates.
set -euo pipefail
: "${IMAGE_REF:?}" "${DIGEST:?}" "${GITHUB_SHA:?}" "${GITHUB_RUN_ID:?}" "${GITHUB_RUN_ATTEMPT:?}" "${GITHUB_SERVER_URL:?}" "${GITHUB_REPOSITORY:?}"
[[ "$GITHUB_RUN_ID" =~ ^[0-9]+$ && "$GITHUB_RUN_ATTEMPT" =~ ^[0-9]+$ ]]
branch="gitops/calendar-${GITHUB_RUN_ID}-${GITHUB_RUN_ATTEMPT}"
manifest=deploy/deployment.yml

git fetch origin main
# Do not propose a superseded build if relevant source changed while CI ran.
git diff --quiet "$GITHUB_SHA" origin/main -- razz-bug-calenderapp/ .grype.yaml .github/workflows/ci.yml scripts/calendar_manifest.py scripts/propose_calendar_manifest.sh scripts/calendar_platforms.sh .github/workflows/verify-calendar-deployment.yml chaincheck/ || {
  echo '::error::Calendar build source changed on main; refusing stale candidate.'
  exit 1
}
git switch --create "$branch" origin/main
python3 scripts/calendar_manifest.py "$IMAGE_REF" --digest "$DIGEST"
if git diff --quiet -- "$manifest"; then
  echo "Manifest already pins this digest; no PR needed."
  exit 0
fi
git config user.name 'github-actions[bot]'
git config user.email 'github-actions[bot]@users.noreply.github.com'
git add -- "$manifest"
git diff --cached --check
git commit -m "chore(gitops): pin calendar image to $DIGEST"
git push origin "HEAD:refs/heads/$branch"
gh pr create --repo "$GITHUB_REPOSITORY" --base main --head "$branch" \
  --title "chore(gitops): update calendar image" \
  --body "Verified candidate: \`$IMAGE_REF@$DIGEST\`

Source commit: \`$GITHUB_SHA\`
Build and evidence: $GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID

Review and merge through the existing main rules. No automatic approval or merge. Argo CD can reconcile the approved digest from main; the separate verification workflow checks the merged manifest."
