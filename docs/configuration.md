# Configuration

[← README](../README.md)

No config file is required. The built-in defaults and groups are part of the binary. Files are read after them, in this order; later files win:

```
(built-in defaults and groups)
/etc/terminal-share/config.toml
/etc/terminal-share/conf.d/*.toml          (alphabetical)
~/.config/terminal-share/config.toml
~/.config/terminal-share/conf.d/*.toml     (alphabetical)
```

- **Settings:** overridden key by key.
- **Groups:** added to the built-in groups. A `[groups.NAME]` with an existing name replaces that group entirely. To extend a group, `include` it in a new one.
- **Unknown keys and malformed patterns:** errors.
- **`--config FILE`** (any command): the built-ins plus `FILE` only. The server it starts uses the same file.
- **Auto-approve:** nothing asks. `deny` rules still refuse plain command lines, but cannot see inside pipes, `&&` or `bash -c`, so treat it as giving the remote side your account. It is fixed when the share starts.
- **Live reload:** running shares reload groups, rules, paths, environment and limits within 2 seconds of a change. A broken file keeps the previous rules. The folder, link, expiry and command-line options stay.
- **Inspect:** `terminal-share config` (files read, effective settings), `terminal-share config --default` (built-in config and groups), `terminal-share groups` (groups by source).

## Settings

| Key | Default | Description |
|---|---|---|
| `listen` | `["127.0.0.1:7700", "docker0:7700"]` | MCP endpoint addresses (`ADDRESS:PORT` or `INTERFACE:PORT`) |
| `default_groups` | `["shell-base"]` | Groups used without `-g` |
| `default_ttl` | `"12h"` | Maximum share lifetime |
| `idle_exit` | `"10m"` | Server exits after this long without shares; `"0"` never |
| `ask` | `false` | Ask before commands no group allows (`--ask`) |
| `auto_approve` | `false` | Answer yes to every approval question (`--auto-approve`); see below |
| `approval_timeout` | `"2m"` | How long an approval waits |
| `notify` | `true` | Desktop notification on approval requests |
| `terminal_control` | `"groups"` | `groups`, `ask` or `off` (see [agents.md](agents.md#typing-into-the-terminal-terminal_run)) |
| `escape_key` | `"ctrl-a"` | Detach key prefix; `"none"` disables it |
| `prompt_marker` | `"⇄ shared"` | Marker in the shared shell's prompt; `""` disables it |
| `history_days` | `30` | Session history retention: days; `0` deletes a session's history when it ends; `-1` keeps it forever |
| `logs` | `false` | Write `server.log` and `audit.log` |
| `[limits]` `timeout` / `max_timeout` | `"2m"` / `"30m"` | Per-command timeout / maximum an agent may request |
| `[limits]` `max_output_bytes` / `max_file_bytes` | 256 KiB / 2 MiB | Output cut-off per stream / largest file for the file tools |
| `[sandbox]` `mode` | `"auto"` | `auto` (Landlock / Seatbelt), `landlock`, `seatbelt`, `off` |
| `[sandbox]` `network` | `"open"` | `open`, or `restricted` to the groups' `connect_ports` |

## History and logs

Files live in `~/.local/state/terminal-share/`:

| Path | Written | Removed |
|---|---|---|
| `sessions/` | always: everything each shared terminal showed (`terminal-share history`) | automatically, by `history_days`, at server start, every hour and at server stop; running sessions are kept |
| `server.log` | only with `logs = true`: server messages | not removed |
| `audit.log` | only with `logs = true`: every agent action, JSON lines | not removed |

- **Without log files:** activity is still shown live in the shared terminal and in `terminal-share log`.
- **Failed server start:** the error is reported by the command that started the server.
- **systemd service:** server messages also go to journald (`journalctl --user -u terminal-share`).

Transcripts contain everything the terminal showed. Treat them like shell history.
