# telegram-mcp (Go)

- Never commit `.env`, `config.toml` or `*.db`, and never print the session, `api_hash` or keychain key in output or logs.
- Live tests against Telegram run only in Saved Messages or a dedicated test group — never send, edit, forward or delete in real chats. Agents test with fakes and temp SQLite; live checks are the user's.
- One process per profile: two connections on one auth key make Telegram return `AUTH_KEY_DUPLICATED` and drop both. Extra `serve` processes share one connection (see `internal/hub`). The user's server is usually running, so agents never start `serve`, `watch`, `login` or `download`/`send` against the real profile.
- The tool set is deliberately small — the essentials, not the upstream Python project's full list. Ask before adding a tool.
- Safety behaviour (allowlist, read-only, delete check, `allowed_roots`, audit log) is documented in README "Safety settings"; update README when it changes.
- CI runs `go vet ./...` and `go test -race ./...`; `make check` runs both and prints only failures. Run it before calling work done.
- Releasing: `scripts/release.sh`; see `docs/releasing.md`, also when CI fails with no steps.
- Spec runs (`/implement-spec`): `scripts/integration-branch.sh`, `ticket-worktree.sh`, `merge-ticket.sh`, `close-ticket.sh`, `cleanup-tickets.sh` (each prints its usage), and the brief in `docs/agents/ticket-brief.md`.
- Quote globs in shell arguments (`grep --include='*.go'`): zsh expands a bare `*.go` first.

## Feed internals

- Schema changes are additive columns in the `added` list in `internal/feed/store.go`, applied when the column is missing; old rows read the default.
- Store mutations wake waiters on commit; callers never publish.
- One consumer row and one pending query in `internal/feed/pending.go` serve `get_new_messages`, settle, health and `watch`; change the read or wake filter there.
- Tool tests talk to the scripted Telegram fake in `internal/tele/teletest/telegram.go`.
- `send_file` sends a file path and inline `content` through the same background job (`internal/mcpserver/media.go`).
