#!/usr/bin/env bash
# cleanup-tickets.sh <integration-branch> [branch-glob...]
#
# After a spec run: removes the worktrees under .claude/worktrees/ whose
# branch matches a glob, then deletes those branches, but only when the
# integration branch already contains them. Anything not merged, or a
# worktree with uncommitted changes, is kept and reported.
# Default globs: ticket-* worktree-agent-* feat/gwf-* fix/review-*
set -uo pipefail

if [ $# -lt 1 ]; then
	echo "usage: $0 <integration-branch> [branch-glob...]" >&2
	exit 2
fi
into=$1
shift
if [ $# -eq 0 ]; then
	set -- 'ticket-*' 'worktree-agent-*' 'feat/gwf-*' 'fix/review-*'
fi
git rev-parse --verify --quiet "$into^{commit}" >/dev/null || {
	echo "no such branch: $into" >&2
	exit 2
}

kept=0
removed=0
deleted=0
for b in $(git for-each-ref --format='%(refname:short)' refs/heads/); do
	hit=no
	for g in "$@"; do
		# shellcheck disable=SC2254
		case $b in $g) hit=yes ;; esac
	done
	[ "$hit" = yes ] || continue
	[ "$b" = "$into" ] && continue
	if ! git merge-base --is-ancestor "$b" "$into"; then
		echo "kept $b: not in $into"
		kept=$((kept + 1))
		continue
	fi
	wt=$(git worktree list --porcelain | awk -v ref="refs/heads/$b" '
		/^worktree /{p=substr($0,10)} $0=="branch " ref {print p}')
	if [ -n "$wt" ]; then
		if git worktree remove "$wt" 2>/dev/null; then
			removed=$((removed + 1))
		else
			echo "kept $b: worktree $wt has changes"
			kept=$((kept + 1))
			continue
		fi
	fi
	git branch -D --quiet "$b" && deleted=$((deleted + 1))
done
echo "cleanup: removed $removed worktrees, deleted $deleted branches, kept $kept"
