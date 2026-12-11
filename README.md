# telegram-mcp

A Telegram [MCP](https://modelcontextprotocol.io) server shipped as one static
binary: no Python, no `uv`, no Docker. It is a focused Go rewrite inspired by
[chigwell/telegram-mcp](https://github.com/chigwell/telegram-mcp), built on
[gotd/td](https://github.com/gotd/td).

> **Status: early.** Login, secure session storage, 17 tools (messages, media,
> forum topics, HTML formatting) and one-command install work (see [Roadmap](#roadmap)).

## Install

Release binaries are built for **Apple Silicon Macs** (darwin/arm64) and
**Linux** (amd64, arm64).

```bash
curl -fsSL https://raw.githubusercontent.com/itskamol/telegram-mcp/main/install.sh | sh
```

It downloads the latest release, verifies its SHA-256
against `checksums.txt` and installs `telegram-mcp` into `~/.local/bin`
(`BIN_DIR=/usr/local/bin` to change, `VERSION=v0.2.0` to pin).

Homebrew:

```bash
brew install itskamol/tap/telegram-mcp
```

The binaries are not signed or notarized by Apple. `install.sh` downloads
with curl, which sets no quarantine flag, and the Homebrew cask clears it on
install, so Gatekeeper does not block either. A binary downloaded by hand
from Releases in a browser needs `xattr -d com.apple.quarantine telegram-mcp`.

On Linux the session key is kept in the Secret Service (GNOME Keyring,
KWallet) over D-Bus, so a desktop session or a running keyring daemon is
needed; on a headless server `login` fails until one is available.

### Downloads from a shell

```bash
telegram-mcp download --chat me --message 171862 [--dir sub] [--file-name name]
```

Downloads a message's attachment through the running server (the one an
MCP client started), with the same limits and allowed directories as
`download_media`, and waits until it is done: progress goes to stderr,
the final path to stdout, and the exit status is 1 on failure. An agent
that can run shell commands can start it in the background and be told
when it exits, instead of calling `download_media` again and again or
polling the file (which appears only when complete). It opens no
Telegram connection of its own and uses the read-only socket. Stopping it
stops the waiting only: the download goes on in the server.

### Sends from a shell

```bash
telegram-mcp send --chat me --file report.pdf [--caption "…"] [--parse-mode markdown]
                  [--as-document] [--reply-to N] [--topic-id N] [--idempotency-key K]
```

Sends a file through the running server, with the same limits and
allowed directories as `send_file`, and waits until it is sent: progress
goes to stderr, the message id to stdout, and the exit status is 1 on
failure. A relative `--file` that exists in the current directory is
taken from there. It uses the full socket, since sending is a write, so a
`read_only` server refuses it. It adds no idempotency key of its own: the
server keys an upload by its arguments, so running the same command again
(or the command a `send_file` "uploading" answer gives) joins the same
upload and never sends twice within 30 minutes. Stopping it stops the
waiting only: the upload goes on in the server.

### Update

```bash
telegram-mcp update           # to the latest release
telegram-mcp update --check   # only say whether there is one
telegram-mcp update --version v0.9.1   # a given release, also older
```

It downloads the release for this OS and CPU, checks it against
`checksums.txt`, and replaces the binary in place. Then restart the MCP
clients that use it (Claude Desktop, Claude Code sessions) and any
`telegram-mcp watch`: a server keeps running its old binary until then,
and a relay of a new version does not talk to a server of an older one.
Installed with Homebrew, update with `brew upgrade --cask telegram-mcp`
instead; `update` says so and leaves the file alone. Before `update`
existed (0.9.2 and older), rerun the `install.sh` line above.

Intel Macs and Windows: build from source (Go 1.26+):

```bash
go install github.com/itskamol/telegram-mcp-go/cmd/telegram-mcp@latest
```

## Set up

1. Create an app at <https://my.telegram.org/apps> to get `api_id` and `api_hash`.
2. Create `~/.config/telegram-mcp/config.toml`:

   ```toml
   api_id = 1234567
   api_hash = "0123456789abcdef0123456789abcdef"
   ```

   `TELEGRAM_API_ID` / `TELEGRAM_API_HASH` override the file.
3. Log in:

   ```bash
   telegram-mcp login          # phone number + code (+ 2FA password)
   telegram-mcp login --qr     # or scan a QR code from Telegram > Settings > Devices
   ```

`telegram-mcp status` shows who is logged in; `telegram-mcp logout` ends the
session on Telegram's side and deletes it locally. `--account work` keeps
several accounts side by side.

## Use with Claude

```bash
telegram-mcp install claude-desktop   # edits claude_desktop_config.json, keeps a .bak
telegram-mcp install claude-code      # runs `claude mcp add --scope user ...`
```

Options: `--name telegram`, `--read-only`, `--account work`, `--force` (replace
an existing entry with the same name). Only the binary path and arguments are
written; no secrets go into client configs.

Or by hand, in `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "telegram": {
      "command": "/usr/local/bin/telegram-mcp",
      "args": ["serve"]
    }
  }
}
```

Or for Claude Code:

```bash
claude mcp add telegram -- telegram-mcp serve
```

## Tools

| Read | Write |
|---|---|
| `get_me` | `send_message` |
| `list_chats` | `send_file` |
| `resolve_username` | `forward_messages` |
| `search_contacts` | `edit_message` (destructive) |
| `list_messages` | `delete_messages` (destructive) |
| `get_message` | `mark_chat_read` |
| `search_messages` | `download_media` (local disk only) |
| `list_topics` | `set_feed_filter` (local consumer settings) |
| `get_media_info` | `save_draft` (destructive: may replace a draft) |
| `view_photo` | |
| `get_new_messages` (with `watch_chat_ids` or `watch_all`) | |

`get_new_messages` and `set_feed_filter` appear only when `config.toml`
watches chats (see [Watching chats](#watching-chats)).

Conventions the tools share, so a model can carry what it learned from one
tool to the next:

- **Names** are `verb_noun`: `list_` returns a collection, `get_` one object,
  `search_` a query; plural nouns take several ids (`delete_messages`).
- **`chat`** (also `from_chat`, `to_chat`) takes the `id` from `list_chats` as
  a number or a string (Bot API style: users positive, groups negative,
  channels `-100…`), an `@username`, or `me`. `list_chats query=` finds a chat
  by title; `search_contacts` lists contacts first. Both always return
  `is_contact` (`true` only for users in the account's contacts), so a
  stranger with the same name is not mistaken for one.
- **Replies and topics**: `reply_to` and `topic_id` work the same in
  `send_message`, `send_file` and `save_draft`; `list_topics` gives topic ids.
- **Drafts**: `save_draft` puts text into a chat's input field instead of
  sending it; the user sends, changes or discards it from any device.
  `mode` decides what happens to a draft already there: `if_empty`
  (default) refuses and shows it, `replace` overwrites, `append` adds a new
  line after it (keeping its formatting and reply), `clear` empties the
  field. Every answer has `previous_draft`; saving what is already there is
  `unchanged: true`, so a retry is safe. `list_chats` shows each chat's
  `draft`.
- **`parse_mode`**: `plain` (default), `markdown` (CommonMark: `**bold**`,
  `*italic*`, `` `code` ``, `[text](url)`, `> quote`, `||spoiler||`) or `html`.
  Markup is parsed locally, so broken markup fails before anything is sent,
  and the length limits apply to the text after markup is removed.
- **`idempotency_key`** on `send_message`, `send_file` and `forward_messages`:
  the key becomes Telegram's `random_id`, so a retry with the same key returns
  the message that was already sent (same `message_id`) instead of sending a
  second copy. A key counts per tool and chat. Timeouts of write tools say
  whether a retry is safe. `edit_message` needs no key: editing a message
  to the text it already has succeeds with `unchanged: true`.
- **Paging**: `list_messages` and `search_messages` return `has_more` and
  `next_offset_id` to pass back as `offset_id`. `get_message` reads one
  message by id; a deleted id, or one from another chat, is an error that
  says retrying will not help.
- **Media**: `media` names the attachment kind. `link_preview` is only the
  preview of a link in the text, not a file; stickers carry `sticker_emoji`.
  `mentions` lists the users the text mentions (`id` and/or `username`).
  Any file attachment (document, voice, audio, video, GIF, sticker) also
  carries `file` (`name`, `mime_type`, `size`, `duration_seconds`) in every
  message tool, the same values `get_media_info` reports; photos and text
  messages have no `file`.
  File names are sanitised like sender names.
  `send_message disable_link_preview=true` sends a link without a preview.
- **Dates** are in the machine's local time zone with their UTC offset;
  `get_me` returns the current local time, and the server's start time
  and uptime.
- **Stale tool lists**: a client can keep an older server's tool
  definitions for the rest of a session, even after a reconnect (seen in
  Claude Code). `get_me`'s description names the version it came from and
  its answer the version that runs; when they differ, start a new session.
- **Errors** say what to do next; Telegram's code stays in brackets, e.g.
  `only messages sent by this account can be edited [MESSAGE_AUTHOR_REQUIRED]`.

## Watching chats

MCP tools are pulled, Telegram pushes. With chats listed in `config.toml`,
`serve` receives Telegram updates and buffers new and edited messages of
those chats, and the `get_new_messages` tool hands them out:

```toml
watch_chat_ids = [-1001889276137]
watch_topics = { "-1001889276137" = [1] }   # optional: only General
feed_retention_days = 7
```

`watch_all = true` buffers every chat of the account instead. It is off by
default because it writes every incoming message to disk. Telegram's
service chat `777000`, which sends login codes, is never buffered, and
`allowed_chat_ids` still limits it. `watch_topics` filters of listed chats
apply with it too. With `watch_all` a new consumer reads nothing until it
chooses its chats with `set_feed_filter` (see Filters below).

- **Consumers**: the server keeps each consumer's position (`consumer`,
  default `"default"`), so a new chat session continues where the last one
  stopped. A consumer used for the first time starts with everything still
  buffered, up to `feed_retention_days` old. `wait_seconds` (up to 45) waits
  for the next message instead of answering empty.
- **Acknowledging**: pass the previous answer's `cursor` as `ack_cursor` once
  those messages are handled. It acknowledges everything up to and including
  that cursor, and the same call returns the next batch, which stays
  unacknowledged until its own cursor comes back. Without `ack_cursor` the
  same batch comes again, so a session that dies mid-batch loses nothing
  (at-least-once). Acknowledging does not mark messages read on Telegram;
  `mark_chat_read` does that, and senders see it; `max_id` stops it at the
  last message you handled.
- **`seq` and `cursor`** are positions in the buffer, not message ids. One
  counter runs across all buffered chats, and an edit takes a new value, so
  a consumer sees gaps in `seq` all the time; only `gap: true` means messages
  were lost: retention dropped messages this consumer would have read (its
  chats and direction) before it acknowledged them. `lost: n` says how many;
  their ids are not kept. Both repeat until you ack that answer's `cursor`.
  Expired messages of chats or directions a consumer does not read are no
  loss for it, and a consumer created after a prune starts with none.
- **Filters**: `set_feed_filter` sets what a consumer reads, and
  `get_new_messages` only reads and acknowledges. `chat_ids` narrows it to
  some of the watched chats (`[]` goes back to all of them); `direction` is
  `in` (messages to the account), `out` (its own) or `both` (the default),
  e.g. `set_feed_filter(consumer="pos", chat_ids=[-1001889276137], direction="in")`.
  The direction follows Telegram's `out` flag, which Telegram never sets in
  Saved Messages (seen live, in history and in updates): there every
  message counts as `in`, the agent's own replies included. An agent that
  both reads and writes Saved Messages must skip the ids `send_message`
  returned to it.
  The filter is saved for that consumer, so later calls and
  `telegram-mcp watch --consumer pos` follow it, and every
  `get_new_messages` answer shows it under `filter`. A field left out keeps
  its value. Filters only narrow: an agent cannot add a chat that
  `config.toml` does not watch.
- **Wake filter**: `set_feed_filter` also sets what ends a wait. `wake` is
  `all` (the default: every message the read filter lets through) or
  `addressed`: the message mentions the account (`mentions_me`), replies to
  one of its messages (`reply_to_me`), or is an incoming private-chat
  message. Telegram marks nothing in Saved Messages as `out`, so there every
  message wakes. `wake_from` lists sender ids (`from_id`) whose messages
  always wake; `[]` clears it. Both are saved with the consumer, e.g.
  `set_feed_filter(consumer="pos", wake="addressed", wake_from=[123456])`.
  The wake filter never hides a message from a read:
  - without `wait_seconds`, `get_new_messages` returns everything pending;
  - with it, the call returns once a waking message is pending, and the
    batch holds every pending message in order, the quiet ones before it
    included as context;
  - a wait that ends with no waking message returns no messages and
    `pending: n`, the number of quiet messages waiting, and the cursor does
    not move;
  - every message carries `wakes: true|false`;
  - a pending loss (`gap`, `lost`) ends a wait, or a settle, at once under
    any wake filter: a loss must reach the agent even when nothing wakes.

  Acknowledging a batch moves the cursor past its quiet messages too.
  `telegram-mcp watch` follows the same wake filter.
- **Settle**: people often write three to five short messages in a row.
  With `settle_seconds` as well as `wait_seconds`, the call does not return
  at the first waking message: it keeps collecting until no new message of
  the consumer's chats (its read filter), waking or quiet, has arrived for
  `settle_seconds`, then returns the whole burst as one batch, e.g.
  `get_new_messages(consumer="pos", wait_seconds=45, settle_seconds=5)`.
  - the settle starts at the first waking message, at once if one is
    already pending, and every later message restarts it;
  - the call still returns by the end of `wait_seconds`, so a chat that
    never goes quiet cannot hold the batch back; `settle_seconds` is capped
    by the wait, which stays capped at 45;
  - with no waking message the wait ends with `pending`, as above;
  - `settle_seconds` without `wait_seconds` is refused with an error, since
    there is no wait to settle within;
  - the ack is saved when the batch is returned, so a cancelled settling
    call acknowledges nothing.
- **Health**: `set_feed_filter(consumer="pos")`, with only a name, changes
  nothing and acknowledges nothing; it answers with the filter, the
  `cursor`, and:
  - `pending`: messages waiting for the read filter, over every batch
    (unlike the `pending` of a wait that ended quiet, which counts only
    quiet ones);
  - `pending_waking`: how many of those the wake filter lets end a wait;
  - `lost`: the `lost` the next batch will report;
  - `last_read`: when the consumer last called `get_new_messages`, left
    out if never; a health read does not move it;
  - `dead_letters`: messages of the account, any chat, that could not be
    buffered (see No lost updates below).

  A consumer that does not exist yet is not created by it and answers as
  a new one would read: cursor and `lost` 0, `pending` everything
  buffered. `get_me` reports the server's `started` time and
  `uptime_seconds`, so an agent can tell that the server restarted under
  it and check its consumer this way.
- **A filter change applies after the acknowledged cursor.** One cursor
  serves all chats and both directions, so messages the old filter skipped
  before it never come back; `list_messages` still has them.
- **`chat_ids` on `get_new_messages`** was removed in 0.8.0, after one
  release as a deprecated alias. A session still holding the old tool list
  gets an error naming the field; use `set_feed_filter(chat_ids=…)`.
- **Edits** replace the buffered message and deliver it again, with the same
  `id` and `edited: true`, at a new position in the feed. When the
  earlier version is still in the buffer, the edit also carries
  `previous_text`: the text before the edit, cut to 500 characters and
  sanitised like message text (no diff is computed). An edit of a message
  the buffer never held, and every new message, has no `previous_text`.
  The who-it-is-for fields below are worked out again for the edited text.
  **Deletes** remove the message. `out: true` marks the
  account's own messages, except in Saved Messages (see above). A message
  this server sends with `send_message` into another private chat can be
  missing: Telegram answers that call with the new id only, not the
  message. In Saved Messages they do arrive.
- **Who a message is for**: every feed message carries `mentions_me`
  (Telegram marks it as mentioning the account, or it names the account's
  id or username) and `reply_to_me` (the replied-to message is the
  account's own). `addressed_to` lists the mentioned users plus the author
  of the replied-to message; in a private chat every incoming message
  lists the account. A reply carries `reply` with the target's `id`,
  `from_id`, `from_name`, `media` and the first 200 characters of its
  `text`, photos and documents included. The target is looked up in the
  buffer first; when it is not there, the server fetches it from Telegram
  once (2-second timeout, remembered for later replies to it). A fetch
  that fails, times out or meets a flood wait is not retried or waited
  out; after a timeout or flood wait no target is fetched for 30 seconds,
  and a target whose fetch failed is not tried again for a minute.
  Then `reply` holds only its `id` and `reply_to_me` is false. A message in a forum topic is not a reply unless
  it replies inside the topic. Messages buffered by an older version read
  as not addressed.
- **Topic filters fail closed**: a message whose forum topic cannot be told
  is not buffered.
- **No lost updates**: gotd's update state lives in the same SQLite database
  and Telegram redelivers what came while the server was off. The handler
  never reports an error to gotd (which would still advance pts): a write is
  retried, then recorded in `feed_dead_letters`, and if even that fails the
  server stops before that update's pts is saved. Health's `dead_letters`
  counts those records.
- Watching is read-only. Messages in the buffer are written by others:
  agents should not act on them without the user.

### Waking an agent: `telegram-mcp watch`

An MCP server cannot wake an idle agent; tools only run when called. A
background command whose output the agent watches can (Claude Code's
Monitor tool notifies on each line). `telegram-mcp watch` is that command:

```bash
telegram-mcp watch --consumer default
```

```json
{"chat_id":-1004325193310,"first_id":1142,"last_id":1143,"count":2,"edits":1,"quiet":3}
```

- `watch` asks the same query as `get_new_messages`, so a chat line always means
  the next read holds a waking message. Only messages the consumer's read
  filter lets through count: its `chat_ids` (all watched chats if it has
  none) and `direction`, so a consumer set to `in` is not woken by the
  account's own messages. Only messages its wake filter wakes on are
  announced: with `wake: "addressed"`, a conversation between other people
  prints nothing, and a mention prints one line.
- One line per chat with new or edited waking messages: ids only, never
  message text, so nothing private ends up in notifications or logs.
  `first_id` and `last_id` are the Telegram message ids of the first and
  last waking message, not `get_new_messages` cursors; `count` is how many
  wake. An edit is announced like a new message; `edits` says how many of
  `count` are edits, so a batch with `edits` equal to `count` holds nothing
  new. `quiet` is how many of the chat's messages the next read also holds
  that do not wake (always 0 with `wake: "all"`). The agent then calls
  `get_new_messages(consumer, ack_cursor)` to read and acknowledge.
- **Loss**: when messages the consumer would have read expired before it
  acknowledged them, `watch` prints `{"lost":3}`, ahead of any chat line,
  whatever the wake filter: the next `get_new_messages` answers at once
  with `gap: true` and the same `lost`. The line comes once when a loss
  appears or grows; the 5-minute reminder (below) does not repeat it, as
  the batch it leads to reports the loss anyway. After an ack past the
  loss, a new loss prints again. A loss ends a settle at
  once, as it ends a `settle_seconds` wait.
- A filter change with `set_feed_filter` applies to a running `watch` at
  once; switching to `wake: "all"` announces quiet messages already pending.
- **Settle**: `--settle 30s` wakes the agent once per burst instead of once
  per message. After the first waking message, `watch` waits until no
  message of the consumer's chats (its read filter), waking or quiet, has
  arrived for 30s, then prints the burst's lines. The rule is the one of
  `settle_seconds`: it starts at the first waking message, also one already
  pending when `watch` starts, and every later message restarts it.
  `--max-wait` (default `120s`) caps the hold from the first waking message,
  so a chat that never goes quiet still prints by then. `watch` has no tool
  time limit, so it can settle for longer than `get_new_messages` (20 to 60
  seconds works well for group chats). The default `--settle 0` prints at
  once, as before. A negative `--settle`, a `--max-wait` of 0 or less, a
  `--settle` longer than `--max-wait`, or a value without a unit (`30`
  instead of `30s`) is refused with an error.
  The loop for a group then is:

  ```text
  telegram-mcp watch --consumer pos --settle 30s --max-wait 2m   # in a monitor
  on each line: get_new_messages(consumer="pos", ack_cursor=<previous cursor>)
                handle the batch, keep its cursor for the next call
  ```

  One `get_new_messages` per burst reads and acknowledges at once; it needs
  no `wait_seconds` or `settle_seconds` of its own, as `watch` already
  waited for the burst to end.
- **Acknowledging from a shell**: `telegram-mcp ack --consumer pos --cursor 1234
  [--account name]` acknowledges up to that cursor through the running
  server, exactly as `get_new_messages(consumer, ack_cursor)` does, and prints
  `acked consumer=pos cursor=1234`; the exit status is 1 with a message when
  no server runs, a different version serves the profile, the server watches
  no chat, or it refuses the cursor (one never delivered to the consumer). A
  cursor below the stored ack is accepted and changes nothing. It needs no
  tool call, so a script can ack after handling a batch. Like the tool call,
  it counts the next waiting message (at most one) as delivered; the consumer's
  next read returns it again.
- It never writes and never acknowledges; delivery guarantees stay with the
  consumer's server-side offset. Waking messages left unacknowledged for 5
  minutes are announced again in the same format, so an
  agent that died mid-batch is woken again; quiet messages alone, or a
  loss line, never are.
  The 5 minutes count from the printed line, not from a settle, and a
  reminder is not settled again; one that falls due while a new burst
  settles comes with that burst's line.
  Unacknowledged waking messages from before `watch` started are announced
  at once.
- It reads databases written by an older server, without the chat filter,
  direction, chats-chosen, loss or wake columns: what is missing reads as
  the default (every chat, both directions, chats chosen, no loss, every
  message wakes), and what exists is read.
- It reads the database read-only next to the running server, without the
  profile lock, and holds no read transaction between checks, so the
  server's WAL checkpoints are never blocked. It checks `PRAGMA
  data_version` every 500ms (about 3 µs of CPU per check) and queries only when another process committed.
- It waits for a database or feed tables that do not exist yet, reopens
  the file if it is replaced, and exits when its output pipe closes or on
  Ctrl-C, `SIGTERM` or `SIGALRM`.
- A monitor with a time limit (Claude Code's Monitor has one) ends `watch`;
  the agent has to start it again. Nothing is missed in between: a new
  `watch` announces every waking message the consumer has not acknowledged.

## Safety settings

All optional, in `config.toml`:

```toml
read_only = true                         # no tool that changes Telegram (also: serve --read-only)
allowed_chat_ids = [123456789, -1001234567890]  # restrict every tool to these chats
max_delete = 20                          # message IDs per delete_messages call
allowed_roots = ["~/Downloads/telegram-mcp"]  # where download_media may write (this is the default)
max_download_mb = 50                     # per file
max_upload_mb = 50                       # per send_file file
```

- `read_only` removes every tool that changes Telegram. Tools that write
  only locally stay: `download_media` (files in `allowed_roots`),
  `get_new_messages` acknowledgements and `set_feed_filter` (consumer
  positions and filters in the local database).
- Text from Telegram is returned as JSON with invisible and control characters
  stripped, and tool descriptions tell the model not to follow instructions in it.
- Outside channels Telegram deletes by message ID alone, with no chat attached.
  `delete_messages` first checks that every ID belongs to the chat you named
  and refuses otherwise.
- Every write is appended to `~/.local/state/telegram-mcp/audit.log` (tool, chat,
  message IDs, error) without message text. A `send_file` line also has the
  file's path (or, for inline content, its `file_name`) and size, never its
  content.
- `download_media` writes only inside `allowed_roots` (symlinks resolved, `..`
  rejected), reduces file names to one safe component, never overwrites an
  existing file, and checks the size before, during and after the download.
  Data goes to a hidden `.telegram-mcp-*.part` file next to the target and
  becomes visible only when every part has arrived.
- A download that does not finish within about 45 s goes on inside the
  server (at most 2 at a time, at most 1 hour each, and ended if no data
  arrives for 2 minutes): `download_media` answers
  `status: "downloading"` with the bytes so far, and the same call later
  returns progress or the path. A message is never downloaded twice at once.
  Stopping the server cancels running downloads and removes their partial
  files; after a crash, the next start removes them (only files named
  `.telegram-mcp-*.part` that it recorded, inside `allowed_roots`). One
  audit line is written per download, when it ends.
- `send_file` is the risky direction (local files leave the machine), so it
  only reads regular files inside `allowed_roots`, refuses hidden paths such
  as `.env` or `.ssh/` (also through symlinks), and checks that the file it
  opened is the one it validated. A send that takes longer than about 45 s
  goes on in the server (at most 2 at a time, apart from downloads), and
  sends the file the first call checked and opened, never a file put at that
  path later; the same call again returns progress or the message. The same
  call, or the same `idempotency_key`, never sends twice, also within 30
  minutes after it was sent. One audit line per send, when it ends.
  `telegram-mcp send` uses the server's full socket and is refused when the
  server runs `read_only` (it has no `send_file` then).
- `send_file` can also send text the agent already holds: `content` and
  `file_name` in place of `path` (exactly one of `path` and `content`).
  Nothing is read from disk, so `allowed_roots` does not apply to it; the
  content must be valid UTF-8 and at most 1 MB (and within
  `max_upload_mb`), and `file_name` is cut to its base name. The allowlist,
  `read_only`, the idempotency key and the audit log apply as for a file
  from disk. There is deliberately no per-call extra root: the caller could
  widen its own sandbox with it.
- `save_draft` never sends. By default it does not touch a draft that is
  already there (it may be the user's own typing), and it never replaces or
  appends to a draft with an attachment. Reading and saving are two calls,
  so text the user types in between can still be overwritten, and a
  Telegram app with the chat open may put its own input text back over the
  saved draft. It is hidden in `read_only`, follows the allowlist, and is
  audited (chat and reply id, never the text).
- `view_photo` shows the model a copy scaled to at most 1280 px (5 MB cap).
- On macOS, `~/Downloads` (the default root), `~/Documents` and `~/Desktop`
  need Files and Folders permission for the app that runs `telegram-mcp`.
  Without it the file tools fail with "operation not permitted" and say so;
  grant the permission or move `allowed_roots` elsewhere.
- Flood waits up to a minute are absorbed; each tool call times out after 55 s.
- Only the user decides what is buffered (`watch_chat_ids`, `watch_all`);
  `set_feed_filter` can narrow that, never widen it. Login codes
  from Telegram's `777000` are never buffered, even with `watch_all`.
- With `watch_all`, a new consumer must choose its chats before its first
  read: `get_new_messages` refuses, before any message reaches the agent,
  until `set_feed_filter` sets `chat_ids` (`[]` chooses every chat on
  purpose). An agent started for one group does not get every private chat
  by default. Its health answer (`set_feed_filter` with only its name)
  shows zero for `pending`, `pending_waking`, `lost` and `dead_letters`
  until then, so the counts cannot tell it about other chats either.
  Consumers that existed before this rule keep reading as they
  did. `telegram-mcp watch` reads `watch_all` from the same `config.toml`
  and prints nothing for such a consumer, not even a loss, until it
  chooses its chats.

## Where files live

Follows the XDG base directory layout, on macOS too (like `gh` and `git`):

| File | Location |
|---|---|
| `config.toml` (you edit it) | `$XDG_CONFIG_HOME/telegram-mcp`, default `~/.config/telegram-mcp` |
| `telegram-mcp.db` (session, peer cache) | `$XDG_DATA_HOME/telegram-mcp`, default `~/.local/share/telegram-mcp` |
| `audit.log` | `$XDG_STATE_HOME/telegram-mcp`, default `~/.local/state/telegram-mcp` |

The database stays out of `~/.config`, so a dotfiles repository never picks
up the session. `TELEGRAM_MCP_HOME=/some/dir` puts all three files in one
directory instead. On Windows everything is in `%AppData%\telegram-mcp`.

Profiles from earlier versions (`~/Library/Application Support/telegram-mcp`
on macOS) are moved automatically on first run; nothing is moved if any
destination file already exists or a server is still running from the old place.

## How the session is stored

| What | Where |
|---|---|
| Session (auth key) | SQLite, encrypted with AES-256-GCM |
| Encryption key | OS keychain (macOS Keychain, Windows Credential Manager, Linux Secret Service) |
| Peer cache | SQLite |
| `api_id`, `api_hash` | `config.toml` |

- The session never sits in plain text: not in `.env`, not in the MCP client
  config, not in the database.
- Directories are `0700` and files `0600`.
- A file lock lets only one process use a profile. Two connections on one auth
  key make Telegram return `AUTH_KEY_DUPLICATED` and drop both.
- A session row is bound to its account name, so it cannot be copied under
  another account.

## Roadmap

- [x] Login (phone, QR, 2FA), status, logout
- [x] Encrypted SQLite session, keychain key, single-process lock
- [x] MCP server over stdio with flood-wait handling and per-tool timeouts
- [x] 17 core tools, plus 2 for watched chats (see [Tools](#tools))
- [x] Safety: output sanitizing, chat allowlist, read-only mode, audit log
- [x] Media: `get_media_info`, `download_media` (allowed roots, size limit), `view_photo`
- [x] HTML formatting for sent messages, forum topics
- [x] One-line installer, `install claude-desktop|claude-code`
- [x] Homebrew tap (`brew install itskamol/tap/telegram-mcp`)

## License

Apache-2.0
