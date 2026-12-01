.PHONY: check

# The CI gates (go vet, go test -race), printing only failures.
check:
	@scripts/check.sh
