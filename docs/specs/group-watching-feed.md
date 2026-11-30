# Spec: a feed an agent can watch a group with

Status: draft, not implemented. Written from the group-watching agent's
feedback (2026-11-28…30, consumer `pos-group`) and the architecture review of
2026-11-30. Decisions marked **(assumed)** were made without the user and
are listed again under *Further Notes*.

## Problem Statement

I run an agent that watches a Telegram group through this server and answers
as me. In three days it handled about 140 messages, and most of its tool
calls were wasted:

- It wakes for every message, even a conversation between two other people.
  About 25 such messages in one afternoon each cost a full
  wake-read-ack-rearm loop and produced no reply.
- People write in bursts of three to five short messages. Each one wakes the
  agent separately.
- A message in the feed does not say who it is for. To find out, the agent
  fetches the replied-to message, opens photos and downloads documents. Most
  turn out to be for someone else.
- A document in the feed is only the word "document". Its name, type and size
  cost another call.
- `gap: true` comes back when nothing was lost, so the agent re-checks the
  chat by hand.
- An edited message arrives again, but the agent cannot see what changed.
- A voice note takes three to five calls: forward it to a transcription bot,
  wait, list the bot chat, list it again because the first reply was a
  progress note. A plain video needs a download, a conversion and an upload.
- Sending a text file means first writing it into an allowed folder.
- After a session restart the agent cannot ask the server where its consumer
  stands.

## Solution

The agent arms one wait and is woken only when a message is for it, once per
burst, and the batch it reads already says who each message is for and what
each attachment is.

- A consumer has a **wake filter** next to its read filter. Messages that do
  not match are still buffered and delivered with the next batch, but they do
  not end a wait and `watch` does not announce them.
- A wait can **settle**: after the first waking message it keeps collecting
  until the chat is quiet, then returns the whole burst.
- Each feed message carries **reply context** (who and what it replies to),
  `mentions_me`, `reply_to_me` and `addressed_to`, and on an edit the
  **previous text**.
- Every message tool reports an attachment's **file name, MIME type, size and
  duration**.
- `gap` is true only when a message this consumer would have read was dropped
  unread, and it says how many.
- `set_feed_filter`, called with only a consumer name, reports that
  consumer's **health**: cursor, pending count, lost count, last read.
- `transcribe` turns a voice note, round video or video into text in one
  call and remembers the result.
- `send_file` accepts **inline text content** with a file name.
- `telegram-mcp watch` follows the same wake filter and settle rule as the
  tool, because both ask the same module.

## User Stories

Waking

1. As a group-watching agent, I want to wait only for messages that mention me, so that other people's conversations do not wake me.
2. As a group-watching agent, I want a reply to one of my messages to wake me, so that I answer follow-ups without being mentioned.
3. As a group-watching agent, I want to name senders whose messages always wake me, so that my manager or a deploy bot is never missed.
4. As a group-watching agent, I want every message in a private chat to count as addressed to me, so that a direct message always wakes me.
5. As a group-watching agent, I want messages that did not wake me to arrive with the next batch, so that I still have the conversation's context when I am addressed.
6. As a group-watching agent, I want a wait that ends without a waking message to tell me how many quiet messages are pending, so that I can choose to read them.
7. As a group-watching agent, I want a call without a wait to return everything pending whatever the wake filter says, so that I can always catch up.
8. As a group-watching agent, I want the wake filter stored with my consumer, so that it survives a session restart.
9. As a user, I want the default wake filter to be "everything", so that existing consumers behave as before.
10. As a user, I want the wake filter to be unable to hide messages from a read, so that a wrong filter delays a message but never loses it.

Bursts

11. As a group-watching agent, I want a wait to keep collecting until the chat has been quiet for a time I choose, so that a burst of short messages is one batch.
12. As a group-watching agent, I want a settling wait to return anyway at the end of the wait, so that a long burst cannot hold my batch back.
13. As a group-watching agent, I want quiet messages that arrive during the settle to extend it too, so that a burst mixing people still arrives whole.
14. As a group-watching agent, I want `watch` to settle the same way before it prints its line, so that the background waiter does not wake me per message.
15. As a group-watching agent, I want `watch` to cap how long it settles, so that a chat that never goes quiet still wakes me.

Acknowledging

16. As a group-watching agent, I want to acknowledge the last batch and wait for the next one in one call, so that a batch costs one feed call.
17. As a group-watching agent, I want an unacknowledged batch to come again, so that a session that died mid-batch loses nothing.
18. As a group-watching agent, I want to acknowledge quiet messages I was shown along with the waking ones, so that my cursor does not fall behind.

Who a message is for

19. As a group-watching agent, I want each feed message to say whether it mentions me, so that my rule for answering is one check.
20. As a group-watching agent, I want each feed message to say whether it replies to me, so that I answer replies and skip replies to others.
21. As a group-watching agent, I want each feed message to list who it is addressed to (the mentioned users and the author of the replied-to message), so that I can split a message with asks for two people.
22. As a group-watching agent, I want the sender and the first 200 characters of the replied-to message on each reply, so that I do not fetch it.
23. As a group-watching agent, I want reply context on photos and documents too, so that I know whether a screenshot is for me before I open it.
24. As a group-watching agent, I want a message whose reply target could not be found to arrive anyway with only the target's id, so that context lookup never delays or loses a message.

Attachments

25. As an agent using any message tool, I want a document's file name, MIME type and size on the message, so that I decide whether to download it without another call.
26. As an agent using any message tool, I want a voice note's or video's duration on the message, so that I know what a transcription will cost.
27. As an agent, I want `get_media_info` and the message to agree about an attachment, so that I never see two descriptions of one file.

Edits

28. As a group-watching agent, I want an edited message to carry its previous text, so that I see what changed.
29. As a group-watching agent, I want an edit of a message I already answered to be marked as an edit, so that I do not answer it as a new message.

Loss and health

30. As a group-watching agent, I want `gap` to be true only when a message of my chats was dropped before I read it, so that I trust it.
31. As a group-watching agent, I want the number of lost messages, so that I know how much to re-read.
32. As a group-watching agent, I want `gap` to stay true until I acknowledge past the loss, so that I cannot miss it.
33. As a new consumer, I want no gap reported for messages dropped before I existed, so that my first read is clean.
34. As a group-watching agent, I want to ask for my consumer's cursor, pending count, lost count and last read time, so that I can recover after a restart.
35. As a group-watching agent, I want the server's uptime in `get_me`, so that I can tell whether the server restarted under me.
36. As a user, I want messages that could not be buffered to be counted in that health answer, so that dead letters are visible.

Transcription

37. As a group-watching agent, I want to transcribe a voice note in one call, so that I do not drive a bot by hand.
38. As a group-watching agent, I want to transcribe a round video and a plain video the same way, so that I need no conversion workaround.
39. As a group-watching agent, I want the call to return the final text and never a progress note, so that I do not poll.
40. As a group-watching agent, I want a transcription remembered per message, so that asking twice costs nothing.
41. As a group-watching agent, I want media over 5 minutes refused at once with a clear message, so that I never wait on a transcription that cannot finish in one call. (If a 5-minute voice note proves too slow for one call, it finishes in the background and a later identical call returns it.)
42. As a user, I want transcription to be off until I configure an engine, so that no audio leaves my account without my choice.
43. As a user, I want the transcription tool hidden in read-only mode and written to the audit log, so that it follows the same safety rules as other sending tools.
44. As a user, I want to name the transcription bot in my config, so that the agent cannot pick another recipient.
45. As a developer, I want to add a second engine without touching the tool, so that an STT API can replace the bot.

Sending

46. As an agent, I want to send text I hold as a file by giving its content and a file name, so that I do not write it to disk first.
47. As a user, I want inline content to pass the same allowlist, read-only and audit rules as a file from disk, so that it is not a way around them.
48. As a user, I want inline content limited to text and to a size cap, so that the tool cannot become a general upload channel.
49. As a user, I want the file name of inline content reduced to a base name, so that it cannot carry a path.

Consistency and maintenance

50. As a group-watching agent, I want `watch` and `get_new_messages` to agree on which messages are pending and which wake me, so that a `watch` line always means a non-empty waking batch.
51. As a user running an older database, I want a new `watch` to keep working against it, so that updating one binary does not break the waiter.
52. As a developer, I want one module to own a consumer's cursor, filters, waiting and gap, so that a change to consumer behaviour is one change.
53. As a developer, I want store mutations to wake waiters by themselves, so that no caller can forget to publish.
54. As a developer, I want tool handlers past their validation to be testable against a scripted Telegram, so that message mapping and sending have tests.

## Implementation Decisions

Order of work. Seven commits, each with green `go vet ./...` and
`go test -race ./...`: media description; feed record; Consumer module;
`watch` on the Consumer module; upload source; scripted Telegram fake;
transcription. The fake may move earlier if a commit needs it.

Media description

- One function describes an attachment: kind, file name, MIME type, size,
  duration, sticker emoji. The shared message conversion and
  `get_media_info` both use it; the three separate walks over document
  attributes go away.
- The message gains an optional `file` object with `name`, `mime_type`,
  `size` and `duration_seconds`. `media` (the kind string) stays as is.
- File names are sanitised like sender names.

Feed record

- The feed gets its own record: the shared message plus feed-only context.
  Fields that need no state (`file`, the list of mentioned users) go into
  the shared conversion, so history tools get them too. Fields that need the
  buffer, another message or the account's own id go into the feed record.
- One ingest step builds the record from a Telegram update. It replaces the
  pass-through conversion call in the update handler.
- Feed-only fields: `mentions_me`, `reply_to_me`, `addressed_to` (user ids
  and usernames), `reply` (`from_id`, `from_name`, `text` cut to 200
  characters, `media` kind), `previous_text` (cut to 500 characters, only on
  an edit whose earlier version is in the buffer).
- `mentions_me` is true when Telegram marks the message as mentioning the
  account, or an entity names the account's id or username. `reply_to_me`
  is true when the reply target's sender is the account. In a private chat
  both rules are replaced by "addressed to me".
- Reply target lookup: the buffer first, then one Telegram fetch with a
  short timeout and a small in-memory cache. Any failure leaves `reply`
  with only the target id. It never retries, never dead-letters and never
  blocks the update past its timeout. **(assumed)**
- Schema: additive columns on the message table for what the wake filter
  queries (`mentions_me`, `reply_to_me`, `from_id`). Old rows read as false
  and are not backfilled. Migration follows the pattern used when the chat
  filter and direction columns were added.
- All new text fields pass the same sanitising as message text.

Consumer module

- A new module in the feed package owns everything about one consumer:
  cursor, ack rule, read filter, wake filter, the `watch_all` "choose chats
  first" rule, waiting, settling, gap and health. The tool handler keeps
  name checking and chat resolution only.
- Its interface is one operation, "acknowledge up to here, then give me this
  consumer's next batch, waiting and settling as asked", plus setting the
  filters and reading health.
- Store mutations (insert, edit, delete, prune) wake waiters on commit. The
  update handler and the delete tool stop publishing.
- Wake filter values: `all` (default), `addressed` (`mentions_me` or
  `reply_to_me`, or any message in a private chat), with an optional list of
  sender ids that always wake. It is set through `set_feed_filter` (`wake`,
  `wake_from`) and stored on the consumer row.
- `get_new_messages` contract:
  - no `wait_seconds`: returns everything pending for the read filter;
  - with `wait_seconds`: returns when a waking message is pending. The batch
    holds every pending message in order, quiet ones included;
  - with `settle_seconds` too: after the first waking message, returns once
    no message of the consumer's chats has arrived for that long, or when
    `wait_seconds` ends;
  - a wait that ends with no waking message returns no items and a
    `pending` count of quiet messages. The cursor does not move;
  - `wait_seconds` stays capped at 45 because of the tool time limit.
    `settle_seconds` is capped by the wait.
- Each item gains `wakes: true|false`, so the agent sees which messages
  caused the wake.
- Gap: at prune time, each existing consumer is checked for rows about to be
  dropped that match its read filter and lie beyond its cursor. The count is
  stored on the consumer row. A batch reports `gap: true` and `lost: n`
  until an ack moves the cursor past the loss. The account-wide
  "pruned through" mark is no longer used for `gap`. A consumer created
  later starts with no loss. Message ids of lost rows are not kept.
  **(assumed)**
- Health: `set_feed_filter` with only a consumer name already returns the
  filter and cursor. It gains `pending`, `pending_waking`, `lost`,
  `last_read` and the account's dead-letter count. `get_me` gains server
  uptime. No `status` tool is added. **(assumed)**
- The settle timer takes its clock from the module's constructor, so tests
  do not sleep.

`watch`

- `watch` asks the Consumer module's pending query through a read-only
  connection. Its own consumer struct and filter SQL go away. Tolerance for
  older database schemas lives in that one query.
- `watch` announces only when a waking message is pending. Its line keeps
  the current format and adds the count of quiet messages.
- New flags `--settle` and `--max-wait` (defaults: 0 and 120 s). `watch` is
  not under the tool time limit, so the 20 to 60 s settle the feedback asks
  for belongs here.
- The cross-process polling, stale re-announce and replaced-file handling
  stay in `watch`.

Upload source

- Uploading takes a source (name, size, reader) in place of an open file.
  Two adapters: a file opened through the path guard, and inline content.
- `send_file` gains `content` and `file_name`. Exactly one of `path` and
  `content` is required. Content must be valid UTF-8, at most 1 MB, and
  `file_name` is cut to its base name. **(assumed)**
- Inline content goes through the allowlist, read-only mode, idempotency
  and the audit log (name and size) exactly like a path. `allowed_roots`
  does not apply to it, and README "Safety settings" says so.
- A per-call extra allowed root is rejected: it would let the caller widen
  its own sandbox.

Scripted Telegram fake

- One shared test fake at the Telegram request seam, where two adapters
  already exist (the real client and per-test fakes). It holds scripted
  chats and messages, answers the history, get, send, forward and file
  requests, and records what was sent.
- No seam is added over the Telegram operations module: about 20 methods
  with one real adapter would be shallow.

Transcription

- One new tool `transcribe` with `chat`, `message_id` and optional `lang`,
  for voice notes, round videos and plain videos alike. The tool picks the
  path from the message's kind; there is no separate tool for video
  (decided by the user, 2026-11-30). It returns `text`, `duration_seconds`,
  `engine` and `cached`. The README tool list and CLAUDE.md note follow.
- Media longer than 5 minutes is refused (decided by the user). The check
  reads `duration_seconds` from the message, so nothing is downloaded or
  sent for a refused message.
- The tool exists only when `config.toml` names an engine. It is hidden in
  read-only mode. Each call writes an audit line.
- Media-bytes seam: "the bytes of this message's attachment, up to a cap" is
  split from where they go. Adapters: the existing disk path with its
  journal and audit, and a bounded in-memory read. `view_photo` moves onto
  the in-memory adapter.
- Engine seam: "audio in, text out, or still working". Adapters: the bot
  engine, and a fake in tests. An STT API engine is a later adapter.
- Bot engine: forwards the message to the bot named in config, then reads
  that chat until the bot's answer to this message has stopped changing for
  a short quiet period, treating edits and follow-up messages alike.
  Naming the bot in config authorises sending to that one chat; no other
  recipient is possible. **(assumed)**
- Plain video: the bot shows buttons the server cannot press, so the bot
  engine sends the audio track as a voice file. That needs `ffmpeg` on the
  PATH. Without it the tool fails with an error that says so. **(assumed)**
- Results are cached in a new table keyed by chat, message, language and
  engine.
- Background finish is conditional. With the 5-minute cap a transcription
  should fit inside one tool call. If the bot observation shows a 5-minute
  voice note takes under 45 s, no background job is built and a slower
  answer is a plain error. Otherwise a call that would pass the tool time
  limit returns `pending`, keeps running in the background following the
  pattern of large downloads, and the same call later returns the cached
  text.
- Only voice, round video and video are accepted. The size cap is the
  download size cap.

Tool descriptions change with the schema. `get_me` already tells an agent
how to spot a stale tool list; the feedback's "ack and wait are separate"
came from one, since both parameters already existed.

## Testing Decisions

A good test here calls a tool, or feeds an update, and checks what comes
back: the batch, the flags, the `watch` line, the request recorded by the
fake. It does not check which SQL ran, which internal function was called
or how the Consumer module is split inside.

Seams, highest first. All but the engine seam exist today.

1. **The MCP tool interface.** An in-memory client session against a server
   built with a feed on a temporary database, as the existing tool-list,
   allowlist and `send_file` guard tests do. Covers `get_new_messages`
   (ack, wait, settle, wake, `pending`, gap, `lost`), `set_feed_filter`
   (wake filter, health), `send_file` content rules, `transcribe`, and the
   new message fields from `list_messages` and `get_message`.
2. **Telegram updates in.** Raw updates are fed to the feed's update
   handler, as its existing tests do, and results are read through seam 1.
   Covers the feed record: mention and reply rules, reply context from the
   buffer and from a fetch, fetch failure, previous text, private chats,
   topics.
3. **The Telegram request seam.** The scripted fake answers requests and
   records sends. Covers reply target fetches, forwards to the bot, uploads
   from inline content, and the history tools' mapping.
4. **`watch` output.** `watch` runs against a temporary database and writes
   to a buffer, as its existing tests do. Covers wake filter, settle,
   `--max-wait`, quiet counts and older schemas.
5. **The engine seam (new).** A fake engine that answers at once, answers
   late, or fails. Covers caching, the background finish and errors.

Cases that must exist because they are today's bugs or gaps:

- a consumer filtered to a quiet chat sees no gap when other chats are
  pruned;
- an old message edited recently, then pruned, raises no gap for consumers
  that had read it;
- a real loss reports `gap` and `lost` until acked past;
- a message stored between the read and the wait still wakes the wait;
- a burst of five messages inside the settle time is one batch;
- a wait under the `addressed` filter ignores a conversation between two
  other people and reports it as `pending`;
- `watch` prints nothing for that same conversation.

Prior art: the store tests (temporary database, upsert, fetch, prune), the
update handler tests (scope, topics, publish on change), the `watch` tests
(announce, stale re-announce, old schemas), the tool tests through an
in-memory session, and the download tests' fakes at the request seam.

Live tests run only in Saved Messages or the dedicated test group. The live
check is one measurement: feed calls per batch and wake-ups per hour for a
scripted conversation in the test group, before and after.

## Out of Scope

- `auto_transcribe` on a consumer.
- An STT API engine. The seam is built; only the bot engine ships.
- `get_thread`, a `status` tool, `summary: true` and `mark_read_on_ack`.
  Each is a new tool or a new mode that this spec does not need.
- Photo thumbnails in the feed.
- A diff of an edit. `previous_text` is given; the agent compares.
- Ids of lost messages. Only the count is kept.
- Backfilling new fields into rows already buffered.
- Raising the 45 s wait cap or the tool time limit.
- Documenting the 4096-character limit and `parse_mode` escaping in tool
  descriptions. Worth doing, but separate.
- A per-call allowed root for `send_file`.
- Splitting the assembly code in the command's entry point.

## Further Notes

Assumptions to confirm before the commit they affect:

1. **Reply target fetch at ingest.** One Telegram request per reply whose
   target is not buffered. Under `watch_all` in busy chats this could meet
   flood limits. The fallback is buffer-only lookup.
2. **Health through `set_feed_filter`** in place of a `status` tool, to
   keep the tool set small.
3. **Lost count without ids.**
4. **`settle_seconds` and `wait_seconds` in seconds**, though the feedback
   wrote `settle_ms`, to match the existing parameter.
5. **Inline content cap of 1 MB, UTF-8 only.**
6. **Config as the authorisation to send to the bot.** The bot engine as
   the first engine is decided (user, 2026-11-30): it works for Uzbek
   today, and the engine seam lets an STT API replace it later without
   touching the tool. Still the user's call per group: forwarding voice
   notes to a third-party bot sends other people's speech outside the
   group.
7. **`ffmpeg` for plain video.** The alternative is to refuse plain video.
8. **How the bot signals "done"** is not known from the code. Whether it
   edits its progress note or sends a second message must be observed in
   Saved Messages before the bot engine is written.

Two false-gap causes were found by reading the pruning query and were not
reproduced. The first commit of the Consumer module starts with failing
tests for both.

Whether Telegram's own "mentioned" mark also covers replies to the account's
messages was not checked. The ingest step computes `reply_to_me` itself, so
the answer changes nothing here.

The consumer that sent the feedback uses a state script around `watch`.
After the `watch` commit its loop becomes: `watch` with a settle, one
`get_new_messages` with the ack of the previous batch, handle, repeat.
