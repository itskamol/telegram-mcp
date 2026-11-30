#!/usr/bin/env bash
# check.sh: the CI gates (go vet, go test -race), printing only what failed.
# Extra arguments go to go test, e.g. scripts/check.sh -count=1 -run TestFeed.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 2

if ! go vet ./...; then
	echo "check: go vet failed" >&2
	exit 1
fi

out=$(go test -race "$@" ./... 2>&1)
status=$?
# Packages that pass ("ok") or have no tests ("?") are noise; show the rest.
printf '%s\n' "$out" | grep -v -E '^(ok|\?)[[:space:]]' || true
passed=$(printf '%s\n' "$out" | grep -c -E '^ok[[:space:]]' || true)
if [ "$status" -ne 0 ]; then
	echo "check: go test -race failed ($passed packages passed)" >&2
	exit 1
fi
echo "check: go vet and go test -race pass ($passed packages)"
