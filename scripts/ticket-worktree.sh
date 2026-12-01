#!/usr/bin/env bash
# ticket-worktree.sh <ticket-branch> <base-branch>
#
# Creates a worktree for one ticket, branched from the tip of <base-branch>
# (the integration branch). The Agent tool's isolation: "worktree" starts
# from the main checkout's HEAD instead, so implementers had to reset onto
# the integration branch; give them this path instead.
# Prints the worktree path on the last line.
set -euo pipefail

if [ $# -ne 2 ]; then
	echo "usage: $0 <ticket-branch> <base-branch>" >&2
	exit 2
fi
branch=$1
base=$2
common=$(cd "$(git rev-parse --git-common-dir)" && pwd)
dir="$(dirname "$common")/.claude/worktrees/$(printf '%s' "$branch" | tr '/' '-')"

git rev-parse --verify --quiet "$base^{commit}" >/dev/null || {
	echo "no such branch: $base" >&2
	exit 2
}
git worktree add --quiet -b "$branch" "$dir" "$base"
echo "created $branch from $base at $(git -C "$dir" rev-parse --short HEAD)" >&2
echo "$dir"
