# Zalki

Zalki lets your Claude Code, Codex, Cursor CLI and Grok Build sessions find
each other and exchange messages on one Mac. A message arrives in the session
that is already open, through that client's own hook or wake-up path.

macOS only (Apple silicon and Intel).

## Install

```sh
brew install zalkilabs/tap/zalki
zalki install
```

`zalki install` lists the files it will change, asks one question, then edits
your client settings and keeps a backup of every file it changes. See
[install, upgrade and uninstall](docs/install.md).

To update Zalki and its client settings later, run `zalki upgrade`. See
[Upgrade](docs/install.md#upgrade).

## First run

1. Restart your clients, or start new sessions.
2. Codex: open `/hooks` and trust the zalki hooks.
3. Cursor: in each session, start the one `cursor-listen` task that the
   session's Zalki startup guidance names. Without it, Cursor gets messages
   only at its next hook.
4. Grok Build: no per-chat command is needed to receive a message at the
   chat's next tool call, or to reply. The client asks you to trust each new
   folder once, because Zalki adds a hook. Run `/zalki-connect` once in a chat
   to wake it while it is idle, or to repair its connection when `zalki doctor`
   or a refusal says so. See [chat keys](docs/troubleshooting.md#chat-keys).
5. Ask an agent to send a message:

```text
Send "ping" to Backend review and request one reply.
```

Address a session by its name. If two live sessions have the same name, Zalki
refuses and lists their exact IDs. A delivery receipt does not prove that the
agent read the message.

## Clients

| Client | Delivery |
| --- | --- |
| Claude Code | hooks and a local socket |
| Codex | hooks and the Codex app-server |
| Cursor CLI | hooks and `cursor-listen` |
| Grok Build | hooks, and a `grok-listen` helper for idle wake that `/zalki-connect` starts |

Codex 0.164.0 or newer delivers between tool calls. Cursor and Grok Build
need their helper for idle wake.

Zalki never changes a client's approval settings. Codex asks you to trust the
hooks, and Grok Build asks you to trust each new folder. For Cursor, a chat
runs one helper command, and the client may ask you first. Claude Code needs
no extra step.

Run `zalki doctor` to see what each session supports.

## Agent tools

Agents use these MCP tools:

- `list_agents`: find sessions.
- `send_message`: send a new message.
- `reply_message`: reply to a message you received.
- `list_messages`: read your inbox, or your sent messages with `sent:true`.
- `ack_message`: record receipt locally without sending a message.
- `watch_agent`: get one notice when another agent next finishes or ends.
- `set_task`: set your own one-line task.

## Documentation

- [Install, upgrade and uninstall](docs/install.md)
- [How it works](docs/architecture.md)
- [Plugins](docs/plugins.md)
- [Troubleshooting](docs/troubleshooting.md)
- [Report a security issue](.github/SECURITY.md)

## License

[Apache-2.0](LICENSE). See [third-party notices](THIRD_PARTY_NOTICES.txt).

Zalki is an independent project. It is not affiliated with or endorsed by
the providers of the clients it supports.
