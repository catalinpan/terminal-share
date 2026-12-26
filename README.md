# terminal-share

> [!WARNING]
> terminal-share connections are unencrypted. This tool was designed for localhost usage, when the AI agent runs in a container on the same host.

Shares a folder and a terminal with an AI agent over MCP. The agent runs only the commands that the granted permission groups allow.

```console
$ cd ~/work/my-app
$ terminal-share share -g dev,containers --ask

terminal-share  /home/user/work/my-app
  link     terminal-share://k3v9q2m7x8...
  mcp      http://127.0.0.1:7700/mcp (this host)
  access   dev,containers · read-write · sandbox landlock · network open · expires 09:44
  run      commands outside the groups require approval
  typing   allowed commands run directly (unsandboxed); others require approval
  note     containers act outside the folder
  agents   1. add the MCP server to the agent, once (name and URL; transport streamable HTTP):
              terminal-share http://127.0.0.1:7700/mcp   # agent on this host
           2. send the agent:
              Connect to the terminal session terminal-share://k3v9… using the terminal-share MCP tools; start with share_info.
  humans   terminal-share connect terminal-share://k3v9… --url http://127.0.0.1:7700/mcp   # from this host

user@host:~/work/my-app ⇄ shared · F1 help$ █
```

- **Platforms:** Linux and macOS, amd64 and arm64.
- **Terminals:** any.
- **Install:** one static binary. No config file required.
- **Agents:** any MCP client with streamable HTTP.

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/catalinpan/terminal-share/main/install.sh | sh
```

Installs the single binary to `/usr/local/bin` (or `~/.local/bin`) after checking its checksum.

Or download the binary from the latest release yourself:

```bash
curl -fsSLo terminal-share "https://github.com/catalinpan/terminal-share/releases/latest/download/terminal-share_$(uname -s | tr '[:upper:]' '[:lower:]')_$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')"
chmod +x terminal-share && sudo mv terminal-share /usr/local/bin/
```

Version pinning, upgrades and the always-on server: [docs/install.md](docs/install.md).

## Quick start

1. Add one MCP server to the agent, once: name `terminal-share`, transport streamable HTTP, URL `http://127.0.0.1:7700/mcp` (from a container: `http://host.docker.internal:7700/mcp`). More: [docs/agents.md](docs/agents.md).
2. Share a folder:
   ```bash
   cd ~/work/my-app
   terminal-share share -g dev --ask
   ```
3. Send the agent the printed link, optionally with a task:
   ```
   terminal-share://k3j… the deploy script fails on web-1, check it
   ```

Agent actions appear in your shell as they happen, and you keep typing in it. `Ctrl-A d` detaches, `terminal-share attach` reattaches, `exit` ends the share and its link. F1 opens the help.

## Safety in brief

- The agent runs only the commands its [permission groups](docs/groups.md) allow; with `--ask`, anything else waits for your approval (with `--auto-approve`, it runs without asking).
- Commands run without a shell, in a sandbox (Landlock on Linux, Seatbelt on macOS) that can write only inside the shared folder.
- Commands the agent types into the terminal itself are **not** sandboxed; by default only group-allowed ones run without a question.

Details and caveats: [docs/security.md](docs/security.md).

## Approvals: ask, or auto-approve

| Start the share with | A command no group allows |
|---|---|
| `terminal-share share -g dev` | is refused by `run`; typed into the terminal, it asks |
| `terminal-share share -g dev --ask` | asks |
| `terminal-share share -g dev --auto-approve` | runs without asking |

`--auto-approve` also answers yes to `ask_allow` and `ask = true` groups (such as `ssh`), and to typed commands with shell syntax (pipes, `&&`, `$VAR`). To make it the default, set `auto_approve = true` at the top of a config file, above any `[groups.*]` table. It is fixed when the share starts, and the share shows a warning.

> [!CAUTION]
> With auto-approve, the agent effectively has your user account. `deny` rules refuse plain command lines such as `rm file`, but not `ls && rm file` or `bash -c 'rm file'`, and typed commands are not sandboxed. Use it only with an agent you trust with your own shell. `--control off` stops it typing into the terminal.

## Documentation

| Page | Contents |
|---|---|
| [Install](docs/install.md) | install.sh, direct download, version pinning, upgrades, always-on server |
| [Connecting agents](docs/agents.md) | MCP settings, containers, other machines, agent tools, typing into the terminal |
| [Usage](docs/usage.md) | The shared shell, all commands, approvals |
| [Configuration](docs/configuration.md) | Config files, settings, history and logs |
| [Permission groups](docs/groups.md) | Built-in groups and their limits, custom groups, command patterns |
| [Security model](docs/security.md) | How it works, permission groups and sandbox, caveats |
| [Development](docs/development.md) | Build, test, CI, releases, changing a built-in group |
| [Testing locally](docs/testing.md) | Try changes from a checkout with a fake agent (`mcp-client`) |

## License

MIT

## AI-generated code

This code has been generated using AI.
