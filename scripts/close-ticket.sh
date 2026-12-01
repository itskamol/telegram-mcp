#!/usr/bin/env bash
# close-ticket.sh <ticket-file> <integration-branch> [--keep text]...
#
# Marks a local ticket (.scratch/<feature>/issues/NN-*.md) done: sets its
# Status line and ticks every acceptance box, except boxes whose text
# contains a --keep string (e.g. --keep "test group" for a live check only
# the user can run). Kept boxes stay open and the Status says so.
set -euo pipefail

if [ $# -lt 2 ]; then
	echo "usage: $0 <ticket-file> <integration-branch> [--keep text]..." >&2
	exit 2
fi
file=$1
branch=$2
shift 2
keeps=()
while [ $# -gt 0 ]; do
	case $1 in
	--keep)
		[ $# -ge 2 ] || { echo "--keep needs text" >&2; exit 2; }
		keeps+=("$2")
		shift 2
		;;
	*)
		echo "unknown argument: $1" >&2
		exit 2
		;;
	esac
done
[ -f "$file" ] || { echo "no such ticket: $file" >&2; exit 2; }

# A box stays open when its text contains a --keep string.
kept() {
	local k
	for k in ${keeps[@]+"${keeps[@]}"}; do
		case $1 in *"$k"*) return 0 ;; esac
	done
	return 1
}

open=0
while IFS= read -r line || [ -n "$line" ]; do
	case $line in '- [ ] '*) kept "$line" && open=$((open + 1)) ;; esac
done <"$file"
status="**Status:** done (merged into $branch)"
[ "$open" -eq 0 ] || status="$status; $open check(s) left to the user"

tmp=$(mktemp)
while IFS= read -r line || [ -n "$line" ]; do
	case $line in
	'- [ ] '*) kept "$line" || line="- [x] ${line#- \[ \] }" ;;
	'**Status:**'*) line=$status ;;
	esac
	printf '%s\n' "$line" >>"$tmp"
done <"$file"
mv "$tmp" "$file"
echo "closed $(basename "$file") ($open left open)"
