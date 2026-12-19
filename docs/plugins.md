# Plugins

A plugin is a program that you install from a local folder. It can read Zalki
events and messages, and answer or send messages. Zalki ships no plugins.

**A plugin is not sandboxed.** It runs as you. It can read and change all of
your Zalki state and all files you can access. Access settings limit only what
Zalki gives it. Install only code you trust.

## Install

```sh
zalki plugins install ./my-plugin
```

Zalki copies the folder to a private place and shows one review screen with one
`[y/N]` question. After yes, it builds the copy, pins the result, records the
access and enables the plugin.

- `--as NAME` installs one more instance with its own data and access.
- `--details` shows source, build and trust details first.
- `--dry-run` builds and checks the folder without touching Zalki state.
- `--yes` skips the screen. It refuses a manifest that asks for send or read
  access. Without a terminal it also needs `--tree-sha256` and
  `--allow-unsandboxed`.

## Manage plugins

| Command | What it does |
| --- | --- |
| `zalki plugins list` | List plugins with version, state, scope and access (`--json` for JSON) |
| `zalki plugins show NAME` | Show install facts and access (`--details` for hashes, `--json` for JSON) |
| `zalki plugins status NAME` | Print state, access and run status (`--json` for JSON) |
| `zalki plugins enable NAME`, `disable NAME` | Turn a plugin on or off |
| `zalki plugins configure NAME --scope all` | Apply standard access to every live session (`none`: to no session) |
| `zalki plugins update NAME [FOLDER]` | Review and replace a plugin; keeps its identity, data, scope and enabled state |
| `zalki plugins remove NAME` | Remove a plugin (it is disabled first) |
| `zalki plugins check NAME` | Test the plugin's transport (also `--exec /abs/path -- ARGS`); a temporary HOME and cwd do not sandbox it |
| `zalki plugins add NAME --exec /abs/path -- ARGS` | Add a built program by hand (disabled) |

Stop a running plugin before you update it. New access in an update starts
unselected; review it in your own terminal. `update NAME --check` exits 0 for
up to date, 2 for an update, and 1 for an error.

## Access

| Kind | Meaning |
| --- | --- |
| `--status` | See state and message status of sessions in scope, with no text |
| `--receive` | Sessions in scope may message `plugin:UUID`. The plugin may answer each message (at most 8 answers, within 24 hours) |
| `--send SESSION` | Send messages to one exact session, unasked, as the plugin (repeat) |
| `--read SESSION` | Read received messages of one exact session, from any sender (repeat) |

`status` and `receive` are standard access: they apply to every live session
when the scope is `all`. `send` and `read` are extended access, for exact
sessions only. What you do not grant is denied.

Set access with `zalki plugins grant NAME --status --receive`. `grant` replaces
all earlier access. `zalki plugins revoke NAME` removes all access and disables
the plugin. Run `grant` and `configure --scope all` in your own terminal.
A plugin installed from a folder can only get the kinds its manifest asks for.

To read one message without starting the plugin or acknowledging it, use
`zalki plugins read NAME --session SESSION --message UUID` or
`zalki plugins inbox-read NAME --message UUID`.

A session can opt out. An agent can run `zalki plugins mute NAME` and
`unmute NAME` for its own session. When a session starts, `ZALKI_PLUGINS=off`
gives it no plugins, and a comma-separated list of names allows only those.

## Run a plugin

Enabled does not mean running. `zalki plugins run NAME` runs one plugin in the
foreground. `zalki plugins supervise` runs all enabled plugins and restarts them
after a failure. After 5 failures in 10 minutes a plugin stays stopped until you
run `zalki plugins restart NAME`. If you have enabled plugins,
`zalki install` can set up one macOS login item that runs the
supervisor. It asks first. Turn it off in System Settings > General > Login
Items & Extensions.

The feed pipe timeout is 1s per write attempt and is shared across its parts.
Set a positive duration with `zalki config set plugins.feed_write_timeout 2s`.

The first time a background plugin starts, Zalki queues one macOS notification.
`zalki plugins logs NAME` shows the last 50 lines of the plugin's private log,
which may hold secrets the plugin prints.

## Plugin commands in your terminal

Run an installed plugin's own commands with `zalki NAME COMMAND ...`, for example
`zalki demo --help`. Put Zalki flags before NAME. Later arguments are passed
literally to the installed, pinned program, including its flags and empty arguments.
Built-in command names and aliases always keep their Zalki meaning.

The command uses the plugin's data folder, your environment and terminal streams,
and returns the program's exit status. It can run while that plugin is served,
and also while it is disabled; it does not start the feed host or change its grants.
Cancellation allows up to five seconds to exit before the program is killed. A changed artifact must be installed again. This runs trusted code with your OS
user access. Zalki's identified-chat refusal is a same-user convention, not owner
attestation or a security boundary.

## Write a plugin

A plugin folder holds `zalki-plugin.json` (up to 16 KiB) and the source:

```json
{
  "api": "zalki-plugin/1",
  "id": "local/my-plugin",
  "version": "0.1.0",
  "name": "my-plugin",
  "language": "go",
  "purpose": "Shown on the review screen",
  "build": ["go", "build", "-trimpath", "-o", "my-plugin", "."],
  "artifact": "my-plugin",
  "access": {"status": true, "receive": false, "send": false, "read": false}
}
```

- `id` is `author/name`: a claim by the author, not a check.
- `language` is `go` or `native`. `native` needs `"build": null`. A `go` build
  may use only `-trimpath`, `-mod=readonly`, `-p=1`, `-p=2`, `-ldflags "-s -w"`,
  one `-o` and local packages.
- `artifact` is the program, a path inside the folder. `args` is optional.
  `access` must ask for at least one kind.

The plugin speaks JSON lines (one frame per line, up to 64 KiB) on stdin and
stdout. The host sends its hello first, the plugin answers with its own hello,
and the host sends `hello_ok`. Then the host sends events, and the plugin
acknowledges each one. The host offers `feed` (status), `inbox` and `reply`
(receive), `send` and `read`, as granted. Example frames are in
`internal/plugins/testdata/plugin-wire/frames.jsonl`.

The process must exit within 2 seconds when stdin closes, and must not
daemonize. Helpers must exit with it and must not keep file descriptor 3. It
gets only `HOME` and `PATH` in its environment. Its working directory is its
own data folder. Zalki keeps its own files for the plugin outside that folder,
so every file in it is yours. Terminal input does not work.

### Requester profile (explicit owner grant)

`zalki plugins grant NAME --status --receive --requester-profile` replaces the
plugin's access and opts it into `requester_profile` in the normal hello.
This grant is never implied by an installation manifest or `--yes`. Updating
removes it; review the new plugin and grant it again separately if wanted.
The executable runs as the owner; grants filter what Zalki exposes.

The request is `{"op":"requester_profile","request_id":"r1","args":{"message":"UUID"}}`.
Only the exact unconsumed request in that installation's inbox qualifies, and it
must have been sent while the current settings were active. A request sent
without the opt-in never qualifies. Revoking denies access; restoring the exact
previous opted-in settings makes matching requests eligible again. Identical
regrant does not require a new request. While settings differ, send a fresh
request to use them. Ordinary inbox delivery is unchanged.
The host derives its sender and generation from the reservation, not the body.
A successful reply's `result.requester` contains only `id`, `generation`, `cwd`,
`native_config_dir`, registered `owner` (pid/start/role), and `liveness`.
This is a registered observation, not independent process-ownership proof or an
effective live permission ceiling. Unknown liveness is not proof of exit.
Read it again before acting; refuse if the two observations no longer match.
Consume ends this access, with no history fallback. Discovery/feed/inbox formats
continue to omit the private profile. The existing 64 KiB frame limit applies.

Malformed input is refused; ordinary failures have no result or echoed details.
Codes are `invalid_input`, `denied`, `stale_requester`, `unavailable`, `too_large`,
and the existing `revoked`/`stale_binding`. A host without this capability cannot
satisfy a plugin that requires it. Old records are denied by default without
rewriting them. A record with the new grant is rejected by older strict readers.
