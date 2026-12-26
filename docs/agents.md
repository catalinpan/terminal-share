# Connecting agents

[← README](../README.md)

Add one MCP server to the agent, once:

| Setting | Value |
|---|---|
| Name | `terminal-share` |
| Transport | streamable HTTP (`http`) |
| URL, agent on this host | `http://127.0.0.1:7700/mcp` |
| URL, agent in a container on this host | `http://host.docker.internal:7700/mcp` or `http://172.17.0.1:7700/mcp` (`docker0`) |

- **No API key:** each share link is its own credential.
- **Containers on Linux:** start them with `--add-host=host.docker.internal:host-gateway`, or use the `docker0` address.
- **Containers on their own network** (e.g. compose): they reach the host through that network's bridge, not `docker0`. Add the bridge to `listen`, e.g. `"br-1a2b3c4d5e6f:7700"` (the name comes from `ip link`).
- **Other machines:** add a LAN address to `listen`. A valid link is still required.
- **Started before the server:** agents load MCP servers at startup. Reconnect the server in the agent, or restart the agent.
- **Check:** `terminal-share setup` prints the URLs and checks the sandbox.

Then send the agent the link, optionally with a task:

```
terminal-share://k3j… the deploy script fails on web-1, check it
```

## Agent tools

`share_info`, `run`, `read_file`, `write_file`, `edit_file`, `list_files`, `search`, `read_terminal`, `terminal_run`, `terminal_keys`.

## Typing into the terminal (`terminal_run`)

Besides sandboxed `run`, the agent can work in the shared terminal itself, including in an ssh session open there:
- **`read_terminal`:** recent terminal output, and whether a prompt is waiting.
- **`terminal_run`:** types one command at the prompt and returns its output. The `ssh` group lets the agent open `ssh HOST` itself (each asks).
- **`terminal_keys`:** sends Ctrl-C, `q` or Escape.

Typed commands run in the real shell, **not in the sandbox**. `terminal_control` (per share: `--control`) sets the rule:

| Value | Behaviour |
|---|---|
| `groups` (default) | Commands the groups allow are typed directly. Everything else asks: other commands, shell syntax (pipes, `$VAR`, `;`), `ask_allow` and `ask = true` groups |
| `ask` | Every typed command asks |
| `off` | The terminal is readable only |

With `--auto-approve`, none of these ask; see [usage.md](usage.md#approvals).

The agent never types while the owner is mid-line, or when the terminal is not at a prompt. Passwords are left to the owner.
