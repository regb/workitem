---
title: Install wi
description: Install the current development build and its runtime dependencies.
---

`wi` is currently distributed from source and follows `main`. It targets Linux first and requires Go 1.26 or newer. Expect development releases to change while the command set settles.

## Prerequisites

Install these programs before building `wi`:

- [Go](https://go.dev/doc/install) 1.26 or newer
- [Git](https://git-scm.com/)
- [Node.js](https://nodejs.org/) 24 or newer with npm, to build the `wi web` client into the binary (not to run it)
- [Pi](https://pi.dev) or [Claude Code](https://code.claude.com/) for coding agents
- [tmux](https://github.com/tmux/tmux) for interactive TUI mode
- [fzf](https://github.com/junegunn/fzf) 0.71+ for the optional `wi switch` picker

Headless agents do not require tmux or fzf. Pi, Claude and Codex (0.177 or later) support TUI and headless modes; Antigravity (`agy` 1.5 or later) runs headless. Claude headless requires Claude Code 2.1.299 or later and the native receipt/identity capabilities used by the adapter. Configure your chosen agent's normal authentication before starting an agent. The Wi skill is embedded in the Wi executable. When an agent starts, the Pi driver exports a private temporary copy and passes it explicitly with `--skill`; do not add a separate copy to Pi configuration. Global skills and settings are not modified.

Check the prerequisites available for your workflow:

```bash
go version
git --version
node --version
pi --help
tmux -V
fzf --version
```

## Build from `main`

```bash
git clone https://github.com/regb/workitem.git
cd workitem
scripts/install-local
```

The installer uses `go install -buildvcs=true`. It installs `wi` into `GOBIN`, or the first GOPATH `bin` directory when `GOBIN` is empty, and prints the installed path.

Make sure the Go binary directory is on `PATH`, then confirm the installation:

```bash
command -v wi
wi version
wi info
```

When Go supplies VCS metadata, development versions include the Git revision and dirty-checkout status. Managed-worktree builds may instead report `devel` without a revision. This identifies the code behind a local installation without a manual development version number.

No setup command is needed, and no configuration file. The first `wi` command adds an agent profile for each coding agent the bundled drivers find installed on `PATH` (Pi, Claude Code), with its absolute executable path; Pi's becomes the default. Check them with `wi agent profile list`, or in the web Settings → Agents page. If you install an agent later, add it with `wi agent profile add NAME --driver DRIVER`. Profiles hold no credentials: each agent logs in on its own.

The daemon starts automatically when an ordinary command needs it. It runs every operation: `wi` commands only parse arguments, call its [API](../../reference/api/), and render the answer. Agents, setup commands and Git run in the daemon with its environment, not your shell's; see [Daemon startup environment](../../reference/configuration/#daemon-startup-environment). You do not need to start tmux before running `wi`; starting a TUI agent creates or reuses the required server and sessions.

## Update

Update the source checkout and install the new build:

```bash
cd /path/to/workitem
git pull --ff-only
scripts/install-local
wi version
```

Commands keep using a running daemon as long as it speaks the same major API version, even if it is an older build, so stop it after installing:

```bash
wi daemon stop
wi daemon doctor
```

The next ordinary command starts the installed version. A schema mismatch requires a matching build and, when applicable, an explicit offline migration. Do not install an older build or force replacement of a newer writer; see [Data and diagnostics](../../reference/data-and-diagnostics/).

## Uninstall

First stop wi-owned agents, terminals, and the daemon:

```bash
wi shutdown
```

Remove the path printed by `scripts/install-local`:

```bash
gobin="$(go env GOBIN)"
[ -n "$gobin" ] || gobin="$(go env GOPATH | cut -d: -f1)/bin"
rm -- "$gobin/wi"
```

This removes the executable but retains work items and conversations. Use `wi info` before uninstalling if you intend to locate or back up those files. Do not manually edit Pi JSONL sessions.

## Repository hooks

Contributors can opt into repository-local checks:

```bash
scripts/install-hooks
```

The pre-commit hook checks Go formatting and runs the short test suite. The post-commit hook installs a clean committed build. These hooks are optional and affect only this clone.

## Next step

Continue with the [Quick start](../quick-start/). It explains the important difference between starting a TUI and submitting a prompt.
