# Permission groups

[← README](../README.md)

## Built-in groups

Built into the binary: no config file needed. A group grants nothing until a share names it.

| Group | What the agent can do | Asks first |
|---|---|---|
| `base` | List, read, search, compare files. No network, no writes | — |
| `shell-base` | `base` plus `curl` (default group) | — |
| `files` | mkdir, cp, mv, rm, touch, chmod, tar | — |
| `git` | Local git: status, diff, log, add, commit, branches; no push or fetch | — |
| `make`, `go`, `node`, `python` | One build tool or toolchain each | — |
| `dev` | `shell-base` + `files` + `git` + `make` | — |
| `docker` | docker / docker compose for the project's containers | — |
| `ssh` | — | `ssh HOST` from the shared terminal |
| [`debug`](../groups/debug.toml) | Look around a machine without changing it: disks and mounts, permissions and ACLs, processes, network (DNS, routes, sockets, firewall rules, TLS), logs, service status, hardware, installed packages. Includes `shell-base` | — |
| [`admin`](../groups/admin.toml) | Everything in `debug`, plus kill and renice processes, start/stop/restart services, attach strace/gdb/perf, capture traffic with tcpdump | each added action (not the `debug` part) |
| [`containers`](../groups/containers.toml) | docker, podman, nerdctl: inspect, start, stop, restart, compose. crictl, ctr: inspect only | — |
| [`kubernetes`](../groups/kubernetes.toml) | kubectl and Helm: get, describe, logs, events, top, render charts | apply, delete, scale, rollout, exec, port-forward… |
| [`terraform`](../groups/terraform.toml) | Terraform and OpenTofu: init, validate, plan, show. Never apply | — |
| [`toolchains`](../groups/toolchains.toml) | Build and test: Go, Node.js, Python (the built-in `go`, `node`, `python`), Rust, Java, Ruby, PHP, .NET, C/C++ | — |
| [`lint`](../groups/lint.toml) | shellcheck, yamllint, hadolint, actionlint, ruff, golangci-lint | — |

The linked groups have one file each in [`groups/`](../groups/); the others are in [`internal/config/default.toml`](../internal/config/default.toml). `terminal-share groups NAME` shows a group's rules.

```bash
terminal-share share                          # default_groups (shell-base)
terminal-share share -g dev,toolchains        # these groups instead
terminal-share share -g +containers           # default_groups plus containers
terminal-share share -g admin                 # debug freely, admin actions ask
terminal-share groups kubernetes              # rules of one group
```

## What to know

- **Allowed commands are typed without asking.** Besides sandboxed `run`, the agent can type commands into your terminal (`terminal_run`), including into an ssh session on a server. With the default `terminal_control = "groups"`, commands a group allows are typed **without asking**, and run unsandboxed, in your shell, possibly as root. So a group that only looks also refuses the options that write files, run other programs or change the system, such as `sort -o`, `tar -x`, `curl -o`, `rg --pre`, `strace -o '|cmd'`, `nc -e`, `ip addr add`, `iptables -F`, `sysctl -w`, `dmesg -C`. `groups/groups_test.go` checks each of these.
- **In the sandbox, the debugging tools see little.** `run` keeps `/proc` closed apart from the command itself, because `/proc` of your other processes holds their environment variables. So `ps`, `lsof`, `ss -p` and `lscpu` don't work there: use them through the terminal.
- **Many need root.** No group allows `sudo`: it would get around every rule. In a root shell (for example `ssh root@server`) they work as they are.
- **Patterns are conservative.** When a command can't be described safely, it is left out, or only its exact forms are listed. `kubectl` must start with its verb (`kubectl get pods -n web`); `systemctl` may have up to two options before it. Anything not allowed is refused, or asked about with `--ask`.
- **Deny rules are final and shared.** They apply whichever group allowed the command, and approval can't override them. For example, `kubernetes` refuses anything that mentions `secret`, even with approval.

## Custom groups

Your [config files](configuration.md) are read after the built-in groups:
- **Add a group:** define a new name.
- **Extend a built-in group:** `include` it in a new group.
- **Replace a built-in group:** define one with the same name. A later definition replaces the whole group, so a file can never quietly widen one.

`terminal-share groups` lists the built-in groups first, then each file's.

```toml
# ~/.config/terminal-share/conf.d/ops.toml
[groups.ops]
description = "debug plus the deploy tool"
include = ["debug"]
allow = ["deployctl status", "deployctl logs"]
ask_allow = ["deployctl rollback"]
env = ["DEPLOY_ENV"]
connect_ports = [443]
```

| Key | Description |
|---|---|
| `description` | Shown in `terminal-share groups` and to the agent |
| `include` | Other groups this one contains |
| `allow` | Command patterns that run without a question |
| `ask_allow` | Command patterns that run after approval of each one |
| `deny` | Command patterns that are always refused, whichever group allowed them |
| `ask` | `true`: `allow` also asks each time |
| `env` | Variables copied from the terminal the share started in |
| `set_env` | Variables to set (`~` and `$VARS` expanded); `env` wins when set |
| `read_paths` / `write_paths` | Extra sandbox locations |
| `unix_sockets` | Sockets commands may connect to |
| `connect_ports` | TCP ports allowed with `network = "restricted"` |
| `reaches_outside` | Marks commands that act beyond the folder; shown as a warning |

## Command patterns

| Pattern | Matches |
|---|---|
| `"ls"` | `ls` with any arguments |
| `"docker ps"` | `docker ps`, `docker ps -a`; not `docker run` |
| `"git log $"` | exactly `git log` |
| `"npm run *"` | `*` is one argument: `npm run test`, not `npm run` |
| `"--out=*"` | glob inside an argument |
| `"find ... -exec"` | `...` is any number of arguments (mostly for `deny`) |
| `"./build.sh"` | a script in the shared folder, by path |
| `'sort ... -[^\-]*o*'` | character class; a literal `-` needs a backslash, so use a TOML literal string (`'...'`) |

Rules match a prefix of the arguments. A malformed pattern is reported as an error instead of silently never matching.

Allowed commands are also typed into the terminal unsandboxed; see [What to know](#what-to-know).
