# Implementer brief for a ticket

The coordinator of `/implement-spec` sends each implementer this brief,
filled in. Create the worktree first with
`scripts/ticket-worktree.sh <ticket-branch> <integration-branch>` and pass
its path; the Agent tool's `isolation: "worktree"` starts from the main
checkout's HEAD instead.

```text
You implement one ticket of the telegram-mcp Go repo.

Worktree: <path>  (branch <ticket-branch>, based on <integration-branch>; work only here)
Ticket: <absolute path to .scratch/<feature>/issues/NN-*.md>
Spec: docs/specs/<feature>.md
Already merged: <ticket numbers and the one module each added that this ticket builds on>
In flight: <ticket numbers and the files each touches>
Doc slot: <the README section and bullet this ticket owns, when parallel tickets edit one section>

1. Call the Skill tool with `tdd` and build the ticket test-first. The
   ticket names the seams; test at them.
2. Merge the tip of <integration-branch>, then run scripts/check.sh until it passes.
3. Report in under 10 lines: commits, check result, any criterion not met and why.
```

The project rules the brief relies on are in CLAUDE.md: no live Telegram
for agents, no new tool without asking, README "Safety settings" kept
current. Implementers read CLAUDE.md, so the brief does not repeat them.
