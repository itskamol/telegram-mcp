# Releasing

```bash
scripts/release.sh v0.11.0            # checks, then pushes the tag; CI releases
scripts/release.sh v0.11.0 --local    # when GitHub Actions cannot run
scripts/release.sh v0.11.0 --dry-run  # checks only
```

The script releases `origin/main` from a clean worktree, so the main
checkout's uncommitted work never ships. Before tagging it checks that the
version is new, that `.goreleaser.yaml` is valid, and that `go vet` and
`go test -race` pass.

## How a release is published

- A `v*` tag starts the `release` job in `.github/workflows/ci.yml`. It runs
  goreleaser, which builds the archives, publishes the GitHub release, and
  pushes `Casks/telegram-mcp.rb` to `itskamol/homebrew-tap`.
- The cask is pushed only when `HOMEBREW_TAP_GITHUB_TOKEN` is set. In CI it
  is a repository secret. Locally `--local` uses `gh auth token`, which can
  push to the tap.
- `telegram-mcp update` and `install.sh` read the GitHub release; Homebrew
  users get it with `brew upgrade --cask telegram-mcp`.

## When CI cannot run

On 2026-11-30 GitHub Actions refused every job because the account was
locked for billing. The job fails in about 3 seconds with no steps, and the
check's annotation names the reason (`gh api
repos/itskamol/telegram-mcp/check-runs/<id>/annotations`). That is not a
test failure: run `scripts/check.sh` locally and release with `--local`.

After a `--local` release the tag's own CI run fails or is skipped. Leave
it: re-running it would try to publish a release that already exists.

## Version numbers

A release that changes behaviour or adds tool parameters bumps the minor
version (v0.9.4 → v0.10.0); fixes bump the patch.

## goreleaser

Install it from homebrew-core: `brew install homebrew/core/goreleaser`.
A plain `brew install goreleaser` picks the `goreleaser/tap` cask, which this
machine's Homebrew does not trust; trusting a tap is the user's call.
The v0.10.0 local release took 16 minutes; `--local` streams goreleaser's
output and keeps a log, so a quiet terminal means it is still building.
