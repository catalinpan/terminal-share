# Usage

[← README](../README.md)

`terminal-share share` works like `screen`:

1. Opens a shell in the shared folder. The server runs the shell, so it survives closing the window.
2. Agent actions appear in that shell as they happen:
   ```
   🤖 $ go test ./...
   │ ok   example/calc  0.012s
   [exit 0 · 1.4s]
   🤖 · edited calc.go (1 replacement(s))
   user@host:~/project$ git diff█
   ```
3. The owner keeps typing in the same shell. Agent lines are printed above the line being typed.
4. `Ctrl-A d` detaches. `terminal-share attach` reattaches. `terminal-share ls` lists sessions.
5. `exit` ends the shell and the link.

Marks:

| Mark | Meaning |
|---|---|
| `🤖 $ cmd` | sandboxed command (`run`); output lines start with `│` |
| `🤖 ⌨ cmd` | command typed at the prompt (`terminal_run`) |
| `🤖 · …` | file action |
| `🤖 Request: …` | approval question |
| `👤` | a person connected with `terminal-share connect` |

The mark comes from the MCP client's name and grants nothing.

Other details:
- **Full-screen programs:** while one runs (vim, less, top), agent lines wait until it exits.
- **Escape sequences:** neutralised in command output, so output cannot retitle the window, write the clipboard or fake a prompt.
- **Prompt marker:** `⇄ shared` (bash: before the `$`; zsh: right side). Set `prompt_marker`; `""` turns it off. `$TERMINAL_SHARE_ID` and `$TERMINAL_SHARE_LINK` are set in the shell.
- **Help:** F1 in the shared shell opens the help. `share-help` prints a cheat sheet with this share's link and commands.

## Commands

| Command | Description |
|---|---|
| `terminal-share share [options] [DIR]` | Share DIR (default: current directory) in a new shell |
| &nbsp;&nbsp;`-g, --groups a,b` | Use these groups instead of `default_groups` |
| &nbsp;&nbsp;`-g +a,b` | Use `default_groups` plus these groups |
| &nbsp;&nbsp;`--ask` | Ask before running commands no group allows |
| &nbsp;&nbsp;`--auto-approve` | Run what would ask without asking; `deny` rules still apply to plain command lines |
| &nbsp;&nbsp;`--control groups\|ask\|off` | What the agent may type into the terminal (default `terminal_control`) |
| &nbsp;&nbsp;`--read-only` | Read only; no changes to files |
| &nbsp;&nbsp;`--network restricted` | Only the groups' `connect_ports` are reachable |
| &nbsp;&nbsp;`--ttl 2h` | End the share after this long (default `default_ttl`, 12h) |
| &nbsp;&nbsp;`-d, --detach` | Start the shell in the background |
| &nbsp;&nbsp;`--watch` | No shell: show activity and approvals here; Ctrl-C ends the share |
| &nbsp;&nbsp;`--no-sandbox` | Share where no sandbox is available |
| `terminal-share attach [ID]` | Reattach to a shared terminal |
| `terminal-share ls` | List shared terminals |
| `terminal-share connect LINK [--url URL]` | Join a share as a person |
| `terminal-share history [ID] [-f] [--plain]` | List saved sessions, or show or follow one |
| `terminal-share log` | Follow agent activity in all shares; answer approvals |
| `terminal-share approve [ID] [--always]` / `deny [ID]` | Answer an approval (default: the oldest) |
| `terminal-share pending` | List open approvals |
| `terminal-share status` | Server, endpoints, shares, warnings |
| `terminal-share groups [-v] [NAME]` | List groups by source, or show a group's rules |
| `terminal-share config [--default]` | Show config files and effective settings, or print the built-in config |
| `terminal-share setup` | Agent connection details and sandbox checks |
| `terminal-share service install\|uninstall` | Always-on server |
| `terminal-share server stop` | Stop the server and end every share |

## Approvals

A command that needs approval waits up to `approval_timeout` (default 2m). Approvals are needed for:
- commands no group allows, with `--ask`
- commands in a group's `ask_allow`, or in a group with `ask = true`

The question appears in the shared shell:

```
🤖 Request: run in the shared folder (sandboxed)
  make deploy
  ❯ 1. Yes
    2. Yes, and don't ask again for this command
    3. No
  ↑/↓ or click to choose · Enter to confirm · Esc to decline
```

- **Answer in the shell:** click, ↑/↓ + Enter, `1`–`3`, or `y` / `a` / `n`. Esc or Ctrl-C declines. This works inside ssh sessions, because terminal-share reads these keys itself.
- **Mistyping:** keys pressed in the first half second are ignored.
- **Answer elsewhere:** `terminal-share approve [--always]` / `deny`, `terminal-share log`, or `share --watch`.
- **Notifications:** a desktop notification is sent (OSC 9: Ghostty, iTerm2, kitty, WezTerm). Set `notify = false` to turn it off.
- **Deny rules are final:** a matching command is refused without a question.
- **No questions:** `share --auto-approve` (or `auto_approve = true`) answers yes to all of them. Deny rules cannot see inside pipes or `bash -c`, so this gives the agent your account.

## The background server

- **Lifetime:** the first `share` starts it, with the same `--config`. It exits `idle_exit` (default 10m) after the last share ends. `terminal-share service install` keeps it running instead ([install.md](install.md)).
- **`listen`** belongs to the running server. After changing it, run `terminal-share server stop` (this ends every share); the next `share` starts it again. Groups and other settings reload live ([configuration.md](configuration.md)).
- **Other config files:** `share` warns when the running server was started with different ones.
- **Its log:** `terminal-share server` runs it in the foreground. `terminal-share status` shows the server, config files, endpoints and shares.
