# Troubleshooting

## Check your setup

```sh
zalki doctor
```

`doctor` prints a checklist: one line per finding, marked `[ok]`, `[note]` (advice)
or `[problem]` (messaging cannot work), the fix under each note and problem, and a
summary line. It also compares each client's settings files with what `zalki upgrade`
would write, without changing them. Each client that is found has a line that says
whether its chats can reply, when a message reaches a busy chat, and what happens to a
message for an idle chat. It exits with 1 when it finds a problem. `zalki doctor --json` prints
the full report: each client Zalki supports (found or not, its version, and how it
can receive), every session with its state, the running Zalki builds, untracked
processes, a Codex hook check and the background plugin setup. `zalki list` prints
only the sessions, one line each.
Add `--json` to `zalki list` or `zalki prune` when a script reads the output.

If `doctor` says the Codex hooks are not trusted (a problem), or that it could not
check them (a note), trust them as described in
[First run](../README.md#first-run), then send a message in each thread.

## Claude Code delivery

Zalki delivers to Claude Code through its local socket, an internal Claude Code
interface. A local write appears as `delivered` in MCP receipts and sent history,
and as `transport_written` in CLI JSON. Acknowledgement confirms receipt. If
delivery stops after a Claude Code update, run `zalki doctor` and report an issue.

## Antigravity CLI delivery

After reopening an Antigravity conversation, enter a prompt there and wait for
it to appear in `zalki list` before sending. If Zalki already refused your
message, send it again.

To turn on idle wake for a chat that did not start the helper, restart `agy`
and enter a prompt in that chat.

## Where is my message?

`list_messages` with `sent:true` shows each message you sent with a `state`:
`queued` (waiting to be sent, or held for the receiver's permission prompt),
`delivered` (the receiver's client has it; nobody confirmed reading it), `read`
(the receiver confirmed it with `ack_message` or `reply_message`), `failed` or
`unknown`. Reading shows in `acknowledged_at` and in the state `read`.

`history` lists the steps of one message, oldest first. Each step has its time
(`at`) and one word (`event`): `created`, `queued`, `held`, `released`,
`delivered`, `read`, `failed` or `unknown`. A message that waited for a permission prompt also shows `held_for`,
how long it waited. Messages from before the history was kept have neither.

A message to a closed chat can stay `queued`. If the chat is replaced, the
state becomes `unknown`: the message may have arrived.

If the original chat is gone and Zalki never got a result from the client,
`zalki prune` sets the state to `unknown` after 30 minutes. Change the time with
`zalki config set messages.unconfirmed_after 1h`. Use `0` to turn this off.

## Chat keys

On this version, Claude Code, Codex and Antigravity CLI tell Zalki which chat
makes each tool call, so a new chat of theirs gets no key. Transcripts written
by older versions can still hold one. Cursor CLI and Grok Build do not tell
Zalki, so each of their chats gets a key that stays in the chat transcript. A
program that runs as your user and can read that transcript can use the key.
Keep those transcripts private.

A Grok Build chat's ID is public. The first claim of a chat gets its key. A chat
whose claim was refused may say `This chat's Zalki key is no longer valid` or
`This chat's Zalki identity has already been claimed`, and `zalki doctor` shows
`Grok Build: ... identity claimed more than once, so it may not be able to send
or reply`. To reclaim the identity, type `/zalki-connect` in that chat. When the
repair works, the previous key stops working. The chat's wake helper may still
be refused, or wait for you to approve it in the client.

## Retired sessions and prune

A session retires when its client reports that it ended or when `zalki prune`
finds that its process has exited. Codex also reports a session end when it
unloads a session, so Zalki marks a Codex session ready instead. Zalki cannot
tell if a Codex session is alive. A plain `zalki prune` keeps Codex sessions.
Use `--session codex:UUID` to retire one, or `--idle-older-than 48h` to retire
idle sessions. You cannot send to a retired session:

```text
destination has retired
destination owner process has exited
```

Pick a live session from `list_agents`. A retired session that calls Zalki gets
`session is retired; registration is required`. Start a new session in that
client.

`zalki prune` cleans up. It retires sessions whose process has exited, deletes
retired records older than 7 days, and removes leftover locks and watch files.
It never deletes message history and never stops a process.

- `zalki prune --dry-run` shows what it would do.
- `--retired-older-than 24h` changes the 7-day window. `0` deletes every
  retired record.
- `--session KIND:UUID` retires one exact session, even if Zalki cannot tell
  whether its process is alive. Repeat it for more sessions.

## Logs

Zalki writes a private JSON log to `logs/zalki.jsonl` in the state folder (where
it is: [install](install.md#install)).

- `--log-file PATH` or `ZALKI_LOG_FILE` moves the log. `-` writes to stderr.
- `--log-level` or `ZALKI_LOG_LEVEL` sets `debug`, `info`, `warn`, `error` or
  `off`.
- `zalki config show` prints the settings in use and where each one came from
  (`--json` for JSON).

- `zalki config set logging.max_file_bytes N` (64 KiB to 50 MiB, default 5 MiB)
  and `logging.old_files N` (1 to 10, default 3) set when the log rotates and how
  many old files are kept. Lowering the number does not delete files.

Plugin output goes to private logs. Read one with `zalki plugins logs NAME`.
The supervisor's own log is `plugins/.supervisor.log` in the state folder.

## Limits you can change

Set one with `zalki config set KEY VALUE`. Running clients use it after you
restart or reconnect them.

| Key | Default | Range | What it limits |
| --- | --- | --- | --- |
| `sends.per_pair_per_hour` | 120 | 1 to 120 | Messages one session takes from one sender in an hour |
| `sends.per_receiver_per_hour` | 400 | 1 to 400 | Messages one session takes from all senders in an hour |
| `wakes.per_pair_per_hour` | 20 | 0 to 1000 | Messages from one sender that may wake an idle chat in an hour (0: no limit) |
| `wakes.per_receiver_per_hour` | 0 | 0 to 1000 | The same for all senders together (0: no limit) |
| `antigravity.wakes_per_hour` | 20 | 1 to 1000 | One more limit, only for Antigravity CLI: turns the wake helper of one chat starts in an hour. Applies when the helper next starts |
| `watches.expire_after` | 12h | 1m to 168h | How long a new watch waits for its agent |
| `plugins.install_timeout` | 10m | 1m to 1h | How long a plugin build may run |

## Common refusals

Messages about a settings file start with its path, for example
`~/.claude.json: ...`. The table leaves that part out.

| Message | What to do |
| --- | --- |
| `The chat is not available now. Try again after it is used.` | Use a Zalki tool in that chat, then retry. |
| `... key "KEY" was edited after Zalki wrote it; restore it or delete that entry, then run zalki upgrade again` | You changed a key Zalki owns. Restore it, or delete the entry (in `config.toml`, the table) and upgrade again |
| `... key "KEY" is already set by you to another value; ...` | Remove that key, or delete the entry or table, then upgrade again |
| `... key "KEY" was edited after Zalki wrote it; restore it or delete that entry, then run zalki uninstall again` | You changed a key Zalki owns. Restore it, or delete the entry (in `config.toml`, the table) and uninstall again |
| `zalki must be one explicit [mcp_servers.zalki] table; ... then run zalki uninstall again` | Rewrite the Codex entry as one `[mcp_servers.zalki]` table, or delete it |
| `cannot remove the zalki table safely; delete it by hand, then run zalki uninstall again` | Delete the `[mcp_servers.zalki]` table and its sub-tables by hand |
| `hooks.EVENT has a zalki hook command you changed; restore it or delete that hook, then run zalki upgrade again` (install and uninstall say `install` and `uninstall`) | You changed the command of a Zalki hook. Restore it, or delete that hook, and run the command again |
| `managed ... MCP entry was edited; review it before removing or upgrading` | Restore the entry Zalki wrote, or delete it by hand |
| `an existing zalki entry differs in key "KEY"; run zalki upgrade, or delete the entry and run zalki install again` | Install found an entry that Zalki did not write |
| `zalki was not installed with Homebrew, so it cannot upgrade its own binary; ...` | Install the new version the way you installed this one, then run `zalki upgrade --config-only` |
| `CODEX_HOME must be an absolute configuration directory` | Set `CODEX_HOME` (or `CLAUDE_CONFIG_DIR`) to an absolute path |
| `ZALKI_AGY_WAKE_FAILED` and a reason (an Antigravity CLI chat could not start its wake helper) | Ask the chat to run the command that `zalki doctor` shows under its Antigravity note, outside the terminal sandbox. Until then, messages arrive at the chat's next model call. To stop the offer, run `zalki config set antigravity.idle_wake false` |
| `change plugin access in your own terminal: zalki plugins grant NAME` | Run the command yourself in a terminal |
| `NAME is disabled; enable it before requesting a restart` | Run `zalki plugins enable NAME` first |

Install, upgrade and uninstall keep a backup of every file they change. See
[install, upgrade and uninstall](install.md).
