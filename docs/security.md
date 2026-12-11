# Security model

[← README](../README.md)

## How it works

```
┌──────────────── host ────────────────────────────────────┐
│ terminal:  terminal-share share -g dev                   │
│              │ (unix socket, owner only)                 │
│              ▼                                           │
│ terminal-share server ── MCP over HTTP :7700 ◄───────────┼── agent
│   • checks the link and the permission groups            │   (host or container)
│   • asks the owner about anything else (--ask)           │
│   • runs each command without a shell, in a sandbox      │
│     that can only write inside the folder                │
│   • shows every action in the shared terminal            │
└──────────────────────────────────────────────────────────┘
```

- **One binary, three roles:** the CLI, a background server (starts with the first share, exits after `idle_exit`), and the sandbox helper.

## Two layers

Both must allow an action.

1. **Permission groups** (and approvals) decide which programs the agent may start. Commands run **without a shell**: `ls; rm -rf ~`, pipes, `$(…)` and redirects are refused, not interpreted.
2. **The sandbox** decides what any process can touch, including programs started by allowed ones (git hooks, npm scripts, `make` recipes).

| | Linux (Landlock) | macOS (Seatbelt) |
|---|---|---|
| Write | Shared folder, private temporary HOME/TMPDIR | Same |
| Read | Folder, system directories (`/usr`, `/etc`, …), configured paths | Everything except the home and temp directories (folder and configured paths excepted) |
| Unix sockets | Listed ones only (Landlock ABI 9+) | Listed ones only |
| Network `restricted` | TCP to `connect_ports` only (Landlock ABI 4+) | Same |

The file tools use Go's `os.Root`: `..` and symlinks cannot escape the folder. `terminal-share setup` and the share banner warn when the kernel cannot enforce a rule.

- **Code runners** (`node`, `python`, `make`, `npm`, `go run`) can do anything the sandbox allows. Groups limit what starts, not what it does.
- **Docker is root-equivalent:** the daemon is outside the sandbox and a compose file can mount `/`. The `docker` and `containers` groups list specific subcommands and refuse `--privileged`.
- **`terminal_run` is not sandboxed:** typed commands run in the real shell.
- **Network:** open by default. Use `--network restricted` or `sandbox.network`.
- **Environment:** commands get a minimal environment. Exported secrets stay out unless a group lists them in `env`.
- **Links:** 160-bit random tokens, valid while the share is open, at most `default_ttl`.
- **macOS:** Seatbelt (`sandbox-exec`) is deprecated by Apple but still used by macOS developer tools.
