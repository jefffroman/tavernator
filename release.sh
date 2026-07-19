#!/usr/bin/env bash
#
# Cut a release with the next available CalVer for today.
#
# Works out today's date, finds the highest sequence already used for it, and
# tags the next one. Everything after that is the release workflow's job.
#
#   ./release.sh                 tag and push, then follow the run
#   ./release.sh --dry-run       say what it would do and stop
#   ./release.sh --yes           skip the confirmation
#   ./release.sh --no-wait       tag and push, do not follow the run
#   ./release.sh --skip-ci-check tag even if CI has not passed on HEAD
#
# The checks exist because a release is hard to take back: clients that install
# one keep it, and withdrawing a release only stops it spreading further.
set -euo pipefail

REPO_SLUG="jefffroman/tavernator"
DRY_RUN=false
ASSUME_YES=false
WAIT=true
SKIP_CI=false

for arg in "$@"; do
  case "$arg" in
    --dry-run)        DRY_RUN=true ;;
    --yes|-y)         ASSUME_YES=true ;;
    --no-wait)        WAIT=false ;;
    --skip-ci-check)  SKIP_CI=true ;;
    -h|--help)        sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $arg" >&2; exit 2 ;;
  esac
done

cd "$(dirname "${BASH_SOURCE[0]}")"
fail() { echo "release.sh: $*" >&2; exit 1; }

command -v git >/dev/null || fail "git is required"
command -v gh  >/dev/null || fail "the gh CLI is required"

# --- checks -----------------------------------------------------------------

BRANCH=$(git rev-parse --abbrev-ref HEAD)
[ "$BRANCH" = main ] || fail "on branch '$BRANCH'; releases are cut from main"

[ -z "$(git status --porcelain)" ] || fail "working tree is dirty; commit or stash first"

git fetch --quiet --tags origin
LOCAL=$(git rev-parse HEAD)
REMOTE=$(git rev-parse origin/main)
[ "$LOCAL" = "$REMOTE" ] || fail "main differs from origin/main; push or pull first"

# A release built from a commit CI has not vetted is the one thing worth being
# stubborn about, since every client will install it unprompted.
#
# This asks the CI workflow directly rather than reading the commit's check-runs.
# Check-runs mixes in every workflow that touched the commit — including the
# release workflow's own jobs on a re-release — and, more importantly, an
# unfinished run reports a null conclusion, which is easy to let through by
# accident. Counting states explicitly makes "still running" a distinct answer
# from "passed", which it very much is.
if [ "$SKIP_CI" = false ]; then
  CI_COUNTS=$(gh api "repos/$REPO_SLUG/actions/workflows/ci.yml/runs?head_sha=$LOCAL&per_page=20" \
    --jq '[.workflow_runs[]] as $r
          | "\($r | length) \($r | map(select(.status != "completed")) | length) \($r | map(select(.conclusion != null and .conclusion != "success")) | length)"' \
    2>/dev/null) || fail "could not read CI status for $LOCAL (pass --skip-ci-check to override)"

  read -r CI_TOTAL CI_PENDING CI_FAILED <<<"$CI_COUNTS"

  [ "${CI_TOTAL:-0}" -gt 0 ] \
    || fail "no CI run found for $LOCAL (pass --skip-ci-check to override)"
  [ "$CI_PENDING" -eq 0 ] \
    || fail "CI is still running on $LOCAL ($CI_PENDING of $CI_TOTAL unfinished); wait for it"
  [ "$CI_FAILED" -eq 0 ] \
    || fail "CI failed on $LOCAL ($CI_FAILED of $CI_TOTAL); fix it or pass --skip-ci-check"
fi

# --- work out the version ---------------------------------------------------

# UTC, because release eligibility is judged against the release server's clock
# and the version's own date is compared with it. A local date could produce a
# tag that clients hold until tomorrow.
TODAY=$(date -u +%Y.%m.%d)

LAST_SEQ=$(git tag -l "v${TODAY}.*" | sed "s|^v${TODAY}\.||" | grep -E '^[0-9]+$' | sort -n | tail -1)
NEXT_SEQ=$(( ${LAST_SEQ:-0} + 1 ))
VERSION="${TODAY}.${NEXT_SEQ}"
TAG="v${VERSION}"

if git rev-parse -q --verify "refs/tags/$TAG" >/dev/null; then
  fail "$TAG already exists"
fi

PREVIOUS=$(git tag -l 'v*' | sort -V | tail -1)
DATA_VERSION=$(sed -n "s/^  DATA_VERSION: *'\{0,1\}\([^']*\)'\{0,1\}.*/\1/p" .github/workflows/release.yml)

echo "  version:   $VERSION"
echo "  previous:  ${PREVIOUS:-none}"
echo "  commit:    $(git log --oneline -1)"
echo "  word list: ${DATA_VERSION:-unknown} (edit DATA_VERSION in the workflow to ship new lists)"
echo

if [ "$DRY_RUN" = true ]; then
  echo "dry run; nothing tagged."
  exit 0
fi

if [ "$ASSUME_YES" = false ]; then
  read -r -p "tag and push $TAG? [y/N] " reply
  case "$reply" in [yY]*) ;; *) echo "aborted."; exit 1 ;; esac
fi

# --- cut it -----------------------------------------------------------------

NOTES=$(git log --oneline "${PREVIOUS:+$PREVIOUS..}HEAD" | head -20)
git tag -a "$TAG" -m "Tavernator $VERSION

${NOTES:-Initial release.}"
git push --quiet origin "$TAG"
echo "pushed $TAG"

if [ "$WAIT" = false ]; then
  echo "watch: gh run watch --repo $REPO_SLUG"
  exit 0
fi

echo "waiting for the release workflow..."
sleep 20
RUN=$(gh run list --repo "$REPO_SLUG" --workflow Release --limit 1 --json databaseId --jq '.[0].databaseId')

for _ in $(seq 1 60); do
  STATUS=$(gh run view "$RUN" --repo "$REPO_SLUG" --json status,conclusion --jq '.status + " " + (.conclusion // "")')
  case "$STATUS" in completed*) break ;; esac
  sleep 20
done

gh run view "$RUN" --repo "$REPO_SLUG" --json jobs --jq '.jobs[] | "  \(.conclusion // .status)\t\(.name)"'

case "$STATUS" in
  "completed success")
    echo
    echo "released: https://github.com/$REPO_SLUG/releases/tag/$TAG"
    ;;
  *)
    echo
    echo "the release run did not succeed. The tag is pushed but nothing was published." >&2
    echo "Fix the cause, then cut a NEW version rather than moving this tag —" >&2
    echo "a tag that already had a failed run is confusing to everyone who sees it later." >&2
    echo "  gh run view $RUN --repo $REPO_SLUG --log-failed" >&2
    exit 1
    ;;
esac
