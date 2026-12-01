#!/usr/bin/env bash
# integration-branch.sh <branch> [spec-file]
#
# Creates <branch> from a freshly fetched origin/main in its own worktree
# under .claude/worktrees/, so the main checkout and its uncommitted work
# stay untouched. With a spec file (e.g. an untracked docs/specs/x.md in
# the main checkout), copies it to the same path and commits it.
# Prints the worktree path on the last line.
set -euo pipefail

if [ $# -lt 1 ] || [ $# -gt 2 ]; then
	echo "usage: $0 <branch> [spec-file]" >&2
	exit 2
fi
branch=$1
spec=${2:-}
root=$(git rev-parse --show-toplevel)
common=$(cd "$(git rev-parse --git-common-dir)" && pwd)
main_root=$(dirname "$common")
dir="$main_root/.claude/worktrees/$(printf '%s' "$branch" | tr '/' '-')"

# A stale local main is how a PR ends up conflicting with work it never saw.
git fetch --quiet origin
git worktree add --quiet -b "$branch" "$dir" origin/main
echo "created $branch at $(git -C "$dir" rev-parse --short HEAD) (origin/main)" >&2

if [ -n "$spec" ]; then
	case $spec in
	/*) src=$spec ;;
	*) src="$root/$spec" ;;
	esac
	rel=${src#"$main_root"/}
	if [ "$rel" = "$src" ]; then
		echo "spec must be inside the repository: $spec" >&2
		exit 2
	fi
	mkdir -p "$dir/$(dirname "$rel")"
	cp "$src" "$dir/$rel"
	git -C "$dir" add "$rel"
	git -C "$dir" commit --quiet -m "docs: $(basename "$rel" .md) spec"
	echo "committed $rel" >&2
fi
echo "$dir"
