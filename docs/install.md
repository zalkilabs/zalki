# Install, upgrade and uninstall

## Install

```sh
brew install zalkilabs/tap/zalki
zalki install
```

`zalki install` lists the files it will change and asks one question
(`[y/N]`). On `y` it edits your client settings and prints `Updated:` for each
file it changed. On anything else it prints `Nothing changed.` Then restart
your clients and follow [First run](../README.md#first-run).

- `zalki install --yes` skips the question. Without a terminal, install needs
  `--yes`.
- `zalki install --dry-run` prints a JSON preview and changes nothing.
- `zalki setup --out DIR` writes drafts of the settings to an empty folder `DIR`
  for review. `zalki setup` without `--out` prints the preview.

With `CODEX_HOME` or `CLAUDE_CONFIG_DIR`, set an absolute path before you
install; the files then live there. Cursor files stay under `~/.cursor`.

By default Zalki keeps its state in `$XDG_STATE_HOME/zalki` (when that is an
absolute path) or `~/.local/state/zalki`, and its settings in
`$XDG_CONFIG_HOME/zalki/config.json` or `~/.config/zalki/config.json`. `--state`
or `ZALKI_STATE`, and `--config` or `ZALKI_CONFIG`, change them. It records what
it wrote in `installation.json` in the state folder.

## What it changes

| Client | File | Change |
| --- | --- | --- |
| Claude Code | `~/.claude/settings.json` | hooks for `SessionStart`, `SessionEnd`, `PermissionRequest`, `PreToolUse`, `PostToolUse`, `UserPromptSubmit`, `Stop`, `StopFailure` |
| Claude Code | `~/.claude.json` | `mcpServers.zalki` with `command`, `args`, `type` |
| Codex | `~/.codex/hooks.json` | hooks for `SessionStart`, `SessionEnd`, `PermissionRequest`, `PreToolUse`, `PostToolUse`, `UserPromptSubmit`, `Stop`, `Interrupt` |
| Codex | `~/.codex/config.toml` | table `[mcp_servers.zalki]` with `command`, `args` |
| Cursor | `~/.cursor/hooks.json` | hooks for `sessionStart`, `sessionEnd`, `beforeSubmitPrompt`, `postToolUse`, `stop` |
| Cursor | `~/.cursor/mcp.json` | `mcpServers.zalki` with `command`, `args` |
| Grok Build | `~/.grok/config.toml` | table `[mcp_servers.zalki]` with `command`, `args` |
| Grok Build | `~/.grok/hooks/zalki.json` | hooks for `SessionStart`, `UserPromptSubmit`, `PostToolUse`, `PostToolUseFailure`, `Stop`, `StopCancelled`, `SessionEnd` |
| Grok Build | `~/.grok/skills/zalki-connect/SKILL.md` | the `/zalki-connect` command to repair a chat or start idle wake in a chat already open at upgrade. If the older tool server is still running with custom paths supplied only through `--state` or `--config`, restart the chat before re-arming the helper. |
| Antigravity CLI | `~/.gemini/config/hooks.json` | hooks for `SessionStart`, `PreInvocation`, `Stop` |
| Antigravity CLI | `~/.gemini/config/mcp_config.json` | `mcpServers.zalki` with `command`, `args` |

Your other settings and hooks stay as they are.

## Backups

Before Zalki changes an existing file, it copies the file to
`<file>.zalki-backup-<random>` and never deletes that copy. If a write fails,
Zalki restores the files it already changed.

## Upgrade

```sh
zalki upgrade
```

This runs `brew upgrade --cask zalkilabs/tap/zalki`, then the new build
refreshes the settings above. It prints `Upgrade successful` when done.
Restart your sessions afterwards so they use the new build.

If the upgrade changes a client's settings, it prints that client's next step.
For Codex, that is to trust the changed hooks again in `/hooks`. Follow the
steps, then run `zalki doctor`.

- `zalki upgrade --dry-run` prints a JSON preview and changes nothing.
- If you ran `brew upgrade` yourself, run `zalki upgrade --config-only`.
- Without Homebrew, `zalki upgrade` fails: install the new binary yourself, then
  run `zalki upgrade --config-only`.

### Codex background service

Codex can run a background service that stays on after you close Codex. After an
upgrade, that service may still run the older Zalki. `zalki upgrade` then offers
to restart it, and `zalki doctor` shows the command:

```sh
codex app-server daemon restart
```

- Run it from a terminal outside Codex.
- It restarts the service for every thread the service runs. Busy work may stop.
  Before it asks, `zalki upgrade` names the threads it knows are busy.
- Open threads may reconnect on their own. If a thread stays disconnected,
  reopen it with `codex resume`.
- A restart can take a few minutes. Zalki never stops it.

### Your own keys and hooks

You may add keys to the Zalki entry, for example `env` in `mcpServers.zalki`.
Upgrade keeps them. It rewrites only the keys Zalki owns:

- Claude Code: `command`, `args`, `type`
- Codex and Cursor: `command`, `args`

In `config.toml`, Zalki replaces only those values. Comments and order stay.
Keep exactly one `[mcp_servers.zalki]` table.

Upgrade refuses, and names the key, in two cases:

- You edited or removed an owned key. Restore it, or delete the entry, then
  run `zalki upgrade` again.
- You set a key that Zalki now owns to another value. Remove it, or delete the
  entry, then run `zalki upgrade` again.

Upgrade also keeps a Zalki hook that you edited and updates only its
`command`, so no second Zalki hook appears. If you changed the command itself
(a wrapper, a redirect or an environment prefix), upgrade stops and names the
event. Restore the command or delete that hook, then run `zalki upgrade` again.
An old extra Zalki hook from an earlier upgrade can cause this stop once.

## Uninstall

```sh
zalki uninstall
```

Uninstall lists the files it will change and asks one question. On `y`, Zalki
removes the hooks and MCP entries it wrote, the `installation.json` record, and
the Zalki login item if one is installed. Hooks you added stay. Message history
stays. `--yes` skips the question (needed without a terminal); `--dry-run`
prints a JSON preview and changes nothing.

Restart your clients afterwards, so they stop loading Zalki. Then remove the
program:

```sh
brew uninstall zalki
```

Run `zalki uninstall` first, because `brew uninstall` does not change your client
settings. A few files stay on purpose: the backups (next to the files they copy,
with `.zalki-backup-` in the name), the state folder with your message history
and logs, the settings file `config.json` if you made one, and an empty
`~/.zalki-install.lock`. To remove them, delete them yourself
([where the folders are](#install)).

If you added keys to the Zalki entry (for example `env`), or added or changed
keys on a Zalki hook, uninstall removes the whole entry or hook with them,
sub-tables included. The preview and the result list the key names, never the
values. The backup of that file keeps the old content, so it may hold secrets.
It is private (mode 0600) and Zalki never deletes it. You may want to delete it
yourself.

If you edited a key that Zalki owns, or the command of a Zalki hook, uninstall
refuses. It names the key (or the event, for a hook). Restore it, or delete the
entry or hook, then run `zalki uninstall` again. See
[troubleshooting](troubleshooting.md#common-refusals).

## Codex tool approval

Zalki never changes approval settings, so Codex may review each Zalki call.
To stop that, add this under `[mcp_servers.zalki]` in `~/.codex/config.toml`
(Codex 0.122 or newer):

```toml
default_tools_approval_mode = "approve"
```

This approves all Zalki tools, including send and reply. Upgrade keeps the
line. Uninstall removes it with the table and lists it. Add it again after you
reinstall.
