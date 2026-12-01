#!/usr/bin/env bash
# release.sh vX.Y.Z [--local | --dry-run]
#
# Releases origin/main as vX.Y.Z. Every mode first checks, in a clean
# worktree at a freshly fetched origin/main: the version is new and
# well-formed, .goreleaser.yaml is valid, and go vet and go test -race pass.
#
#   (default)  pushes an annotated tag; the ci workflow's release job runs
#              goreleaser, publishing the GitHub release and the Homebrew
#              cask in itskamol/homebrew-tap.
#   --local    for when GitHub Actions cannot run (on 2026-11-30 the account
#              was locked for billing): also runs goreleaser here, with
#              GITHUB_TOKEN and HOMEBREW_TAP_GITHUB_TOKEN taken from the
#              environment or from `gh auth token`. The tag's own CI run then
#              fails or is skipped; do not re-run it, the release exists.
#   --dry-run  only the checks; no tag, nothing published.
#
# Needs goreleaser v2. Install it from homebrew-core
# (`brew install homebrew/core/goreleaser`); the goreleaser/tap tap is not
# trusted on this machine.
set -euo pipefail

usage() {
	echo "usage: $0 vX.Y.Z [--local | --dry-run]" >&2
	exit 2
}
[ $# -ge 1 ] && [ $# -le 2 ] || usage
version=$1
mode=${2:-tag}
case $mode in tag | --local | --dry-run) ;; *) usage ;; esac
if ! printf '%s' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
	echo "version must look like v1.2.3, got: $version" >&2
	exit 2
fi

# RELEASE_REF releases another commit; it exists for testing --dry-run.
ref=${RELEASE_REF:-origin/main}
tap_repo=itskamol/homebrew-tap
cask=Casks/telegram-mcp.rb
# gh pages its output in a terminal, which stops the script at (END).
export GH_PAGER=cat

need() { command -v "$1" >/dev/null || { echo "$1 is not installed. $2" >&2; exit 1; }; }
need gh "Install the GitHub CLI and run gh auth login."
need go ""
[ "$mode" = --dry-run ] || [ "$mode" = tag ] || need goreleaser "Run: brew install homebrew/core/goreleaser"

git fetch --quiet --tags origin
if git rev-parse --verify --quiet "refs/tags/$version" >/dev/null; then
	echo "tag $version already exists" >&2
	exit 1
fi
latest=$(git tag --list 'v*' --sort=-v:refname | head -1)

common=$(cd "$(git rev-parse --git-common-dir)" && pwd)
dir="$(dirname "$common")/.claude/worktrees/release-$version"
git worktree add --quiet --detach "$dir" "$ref"
trap 'git worktree remove --force "$dir" >/dev/null 2>&1 || true' EXIT
cd "$dir"
echo "release $version from $ref at $(git rev-parse --short HEAD) (latest tag: ${latest:-none})"

if command -v goreleaser >/dev/null; then
	goreleaser check
else
	echo "goreleaser not installed: skipping the config check (CI checks it)" >&2
fi
"$dir/scripts/check.sh"

if [ "$mode" = --dry-run ]; then
	echo "dry run: checks pass; no tag pushed"
	exit 0
fi

git tag -a "$version" -m "$version"
git push --quiet origin "$version"
echo "pushed tag $version"

if [ "$mode" = tag ]; then
	echo "the ci workflow releases it; follow with: gh run watch \$(gh run list --branch $version --limit 1 --json databaseId --jq '.[0].databaseId')"
	exit 0
fi

# Stream goreleaser's output (it takes several minutes) and keep a log.
log="${TMPDIR:-/tmp}/telegram-mcp-release-$version.log"
token=${GITHUB_TOKEN:-$(gh auth token)}
GITHUB_TOKEN=$token HOMEBREW_TAP_GITHUB_TOKEN=${HOMEBREW_TAP_GITHUB_TOKEN:-$token} \
	goreleaser release --clean 2>&1 | tee "$log"
echo "log: $log"

repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
gh release view "$version" -R "$repo" --json url,isDraft,assets \
	--jq '"release: \(.url) draft=\(.isDraft) assets=\([.assets[].name] | join(", "))"'
got=$(gh api "repos/$tap_repo/contents/$cask" --jq .content | base64 -d | sed -n 's/^ *version "\(.*\)"/\1/p' | head -1)
if [ "$got" = "${version#v}" ]; then
	echo "cask: $tap_repo $cask is at $got"
else
	echo "cask: $tap_repo $cask is at ${got:-unknown}, expected ${version#v}" >&2
	exit 1
fi
