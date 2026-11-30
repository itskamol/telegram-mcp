#!/usr/bin/env bash
# merge-ticket.sh <branch> <message>
#
# Run inside the integration worktree: merges <branch> with a merge commit,
# then runs scripts/check.sh. On a conflict it lists the conflicted files
# and stops, leaving the merge in progress to resolve (or `git merge --abort`).
set -uo pipefail

if [ $# -ne 2 ]; then
	echo "usage: $0 <branch> <message>" >&2
	exit 2
fi
here=$(cd "$(dirname "$0")" && pwd)

if ! git merge --no-ff --quiet -m "$2" "$1"; then
	conflicts=$(git diff --name-only --diff-filter=U)
	if [ -n "$conflicts" ]; then
		echo "merge-ticket: conflicts in:" >&2
		printf '  %s\n' $conflicts >&2
	fi
	exit 1
fi
echo "merged $1 at $(git rev-parse --short HEAD)"
"$here/check.sh"
