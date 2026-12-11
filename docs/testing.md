# Testing locally

[← README](../README.md)

Try a change by hand from this checkout. Nothing is installed, and `/etc` and
`~/.config` are not used. For the automated tests and CI, see
[development.md](development.md).

## 1. Build

You need Go 1.26 or newer (`go version`).

```sh
cd /path/to/terminal-share
make build mcp-client
```

This makes two binaries:

- `bin/terminal-share` is the tool itself.
- `bin/mcp-client` is a small stand-in for the Agent, so you can test without the Agent.

Without `make`:

```sh
go build -o bin/terminal-share ./cmd/terminal-share
go build -o bin/mcp-client ./local-test/mcp-client
```

## 2. Share a test folder with your own config

`local-test/config.toml` is a commented example config. Copy it (the copy is gitignored) and edit it as you like:

```sh
cp local-test/config.toml my-config.toml
```

Share a throwaway folder with it:

```sh
REPO=$PWD                       # this checkout
mkdir -p /tmp/ts-test && cd /tmp/ts-test
echo "hello" > README.md

$REPO/bin/terminal-share share --config $REPO/my-config.toml
```

This prints a link (`terminal-share://…`) and opens the shared shell; see [usage.md](usage.md) for how it behaves and for every `share` option (`-g`, `--ask`, `--read-only`, `--watch`, …). Inside that shell, `$TERMINAL_SHARE_LINK` holds the link.

`--config FILE` works with every command, before or after the command name, as `--config FILE` or `--config=FILE`. It reads the built-in defaults, then your file, and nothing else. Setting `TERMINAL_SHARE_CONFIG=FILE` does the same. Check what it gives with `config --config my-config.toml` and `groups --config my-config.toml -v`.

The first `share` starts the background server with the same `--config`. The example config stops it 2 minutes after the last share ends, so a changed `listen` takes effect quickly. To watch the server's log, run it in the foreground in a separate terminal before sharing:

```sh
$REPO/bin/terminal-share server --config $REPO/my-config.toml
```

More on the server: [usage.md](usage.md#the-background-server).

## 3. Act as the agent with mcp-client

In the shell the share opened, `mcp-client` picks the link up from `$TERMINAL_SHARE_LINK`:

```sh
R=/path/to/terminal-share      # this checkout

$R/bin/mcp-client tools                                  # list the tools
$R/bin/mcp-client share_info                             # what the Agent sees first
$R/bin/mcp-client run command='ls -la'                   # allowed
$R/bin/mcp-client run command='git push'                 # denied by a rule
$R/bin/mcp-client run command='python3 -V'               # not in any group
$R/bin/mcp-client run command='ls /home'                 # stopped by the sandbox
$R/bin/mcp-client read_file path=README.md
$R/bin/mcp-client write_file path=notes.txt content='written by the Agent'
$R/bin/mcp-client edit_file path=notes.txt old_text=Agent new_text=me
$R/bin/mcp-client list_files recursive:=true
$R/bin/mcp-client search pattern=hello
```

`key=value` sends text. `key:=value` sends JSON: numbers, `true` or `false`, and lists such as `argv:='["ls","-la"]'`. From another terminal, pass the link with `--share terminal-share://…`.

Each call shows up in the shared shell as it happens. To see the Agent's commands live with real output, try a slow one: `$R/bin/mcp-client run command='find / -maxdepth 2'`.

**Detach, reattach and history:**

```sh
# in the shared shell: Ctrl-A d
$R/bin/terminal-share ls                      # the session, detached
$R/bin/mcp-client --share terminal-share://… run command='date'   # the Agent works on
$R/bin/terminal-share attach                  # back, with what happened meanwhile
$R/bin/terminal-share history                 # saved sessions
$R/bin/terminal-share history ID --plain      # everything the terminal showed
$R/bin/terminal-share history ID -f           # follow it live from another terminal
```

`terminal-share log` in a second terminal still shows a one-line-per-action summary of all shares.

### The Agent typing in the terminal

The shared shell's prompt is marked: `you@host:~/ts-test ⇄ shared · F1 help$` (F1 opens the help). From a second terminal:

```sh
L=terminal-share://…    # the link from the banner
$R/bin/mcp-client --share $L read_terminal lines:=20            # what the terminal shows
$R/bin/mcp-client --share $L terminal_run command='ls -la'      # allowed: typed straight away
$R/bin/mcp-client --share $L terminal_run command='python3 -V'  # not listed: choose "Yes" in the shared terminal
```

The command appears in the shared terminal as `🤖 ⌨ ls -la`, typed at your prompt, and its output goes back to the client. SSH somewhere in the shared terminal first, and the same `terminal_run` runs on that server. With `--control ask`, every typed command asks.

### Approvals

1. Start the share with `--ask`.
2. From a second terminal, run `mcp-client --share terminal-share://… run command='python3 -V'`. It waits for your answer, and the shared shell shows `? waiting for your approval`.
3. Answer in the shared shell (or any terminal):

```sh
$R/bin/terminal-share pending
$R/bin/terminal-share approve            # or: approve --always, or: deny
```

## 4. Test with a real agent

Connect the agent as in [agents.md](agents.md), paste the link into it and ask it to use the folder.
