# WorkItem

`wi` runs AI-assisted development as work items. A work item is one bounded task and the single record of everything that task needs:

- **the issue**: title, description, labels, state, notes and history;
- **the change**: its own branch, from a recorded commit, in a managed Git checkout;
- **the conversation**: the coding agent working on it, resumable across restarts;
- **the review**: captured revisions, comment threads, verdicts, the merge request and the merge.

## Why wi?

Agents make work cheap to start and hard to keep track of. Ten tasks in flight are ten agent sessions, ten branches and ten review states, usually spread over an issue tracker, hand-made worktrees, terminals and a code review tool, with the links between them in your head.

Most agent tools organize this around the session: a chat with a checkout attached. `wi` organizes it around the task, and keeps the issue, the change and the review in one place:

- **Starting an issue starts the work.** The agent gets a checkout on the item's branch and reads the item's description. Nothing is copied between tools.
- **A finished turn is a revision to review.** `wi` snapshots the checkout when the agent stops. You comment on that revision, and the agent that wrote it receives the review in the same conversation.
- **The merge is recorded on the item**, with the revision that went in. Later, the item answers why a change exists: the task, the conversation that produced it, and the review it passed.
- **`wi` tracks which item needs you**: an idle agent, a question, a merge to perform, an access request, a problem. Busy and waiting work stays out of the way.

Items also work together. An item's agent can delegate to other items, which branch from its work, merge back into it and report to it, so one item can orchestrate many. This stays under control because an agent is never you: each acts as its item, with its own credential and explicit access levels. By default an agent asks for a merge and its owner performs it, and agents can run in a sandbox, container or VM that reaches only their own clone.

Everything runs in one local daemon. The `wi` command, the tmux integration and the browser client (`wi web`) are clients of the same API, and the agents are the ones you already use: Pi, Claude Code, Codex or Antigravity, in their own terminal interface or headless.

Read the [documentation](https://regb.github.io/workitem/) for installation,
concepts, workflows, and command reference.

## Project status

`wi` is pre-release software. The command set and stored data may change between
commits, and only the latest `main` branch is supported. For now, install from
source with `scripts/install-local`. `wi version` reports build identity and includes the Git revision when Go provides VCS metadata. Some managed-worktree builds report `devel` without a revision.

Do not rely on `wi` for production use or as the only copy of important work.
Bugs may corrupt or delete work-item data, worktrees, or uncommitted files. Keep
important changes committed and maintain separate backups. Use this software at
your own risk.

## Quick start

Install the current checkout:

```bash
git clone https://github.com/regb/workitem.git
cd workitem
scripts/install-local
```

No setup command or configuration file is needed: the first `wi` command adds an
agent profile for each coding agent it finds installed (Pi, Claude Code), Pi's
as the default. See them with `wi agent profile list`.

Register a repository, then create and start work from a task description:

```bash
wi repo add project --from /path/to/git/repository
# Upstream is inferred from the checkout’s origin, if available.
# Use --local during onboarding for local-only integration.
wi repo status project --fetch
wi repo sync project
wi new --title "Add API retries" --repo project --desc-file task.md --start
wi switch add-api-retries
```

`--start` activates the item, gives it a checkout and an agent, and asks the agent to read the description with `wi show`. Without it, `wi new` only files backlog work. `--prompt TEXT` starts the agent with your own message instead.

Registering a repository authorizes its project-local agent resources in its managed worktrees; register only repositories whose code you are willing to run. See [Repositories](https://regb.github.io/workitem/concepts/repositories/) and the [Quick start](https://regb.github.io/workitem/getting-started/quick-start/).

Review, merge, and close the work:

```bash
wi list                               # what needs you
wi review diff --item add-api-retries # the agent's latest revision
wi send --item add-api-retries "Also cover the final-timeout case."
wi merge --item add-api-retries
wi close add-api-retries
```

Use `wi help <command>` for current flags and safety rules.

## Browser access

`wi web` serves a work list and agent chat to a browser. It has no sign-in:
whoever reaches it controls your agents. It binds only to loopback or to a
private Unix socket, and an authenticating proxy, such as Tailscale or
Cloudflare Tunnel, brings it to your other devices.

### Install on the machine

From source, with Go and Node.js 24 or newer (Node.js only builds the browser
client into the binary):

```bash
git clone -b web/frontend https://github.com/regb/workitem.git
cd workitem
scripts/install-local --clean
```

With Nix, which builds the client from its lockfile and embeds it:

```bash
nix profile install github:regb/workitem/web/frontend
# or pin a revision: github:regb/workitem/<commit>
```

A plain `go install` embeds only a placeholder page. Then register
repositories as in the quick start, as the user whose agents and Git
credentials Wi should use, never as root.

### Expose it through Tailscale (recommended)

Tailscale keeps the page on your tailnet, encrypted end to end between your
devices, and its access controls decide who reaches it. On Linux, serve on a
socket only your user can open, declare the exact address browsers will use,
and let Tailscale forward to it:

```bash
wi web --socket "$XDG_RUNTIME_DIR/wi-web/web.sock" \
  --access-url https://HOST.TAILNET.ts.net:8448 \
  --identity-header Tailscale-User-Login
tailscale serve --bg --https=8448 "unix:$XDG_RUNTIME_DIR/wi-web/web.sock"
```

The macOS Tailscale app cannot open your sockets; there, use
`wi web --port 8787 --access-url https://HOST.TAILNET.ts.net:8448` and
`tailscale serve --bg --https=8448 http://127.0.0.1:8787`.

The web chat guide's
[access from other devices](docs/src/content/docs/guides/web-chat.md#access-from-other-devices)
covers every self-hosting option: Tailscale on Linux and macOS, Cloudflare
Tunnel with Access for any browser, and what each one can see.

- The proxy is the only sign-in. Use `tailscale serve`, never
  `tailscale funnel`, and restrict which tailnet users and devices reach the
  machine with Tailscale access controls.
- Prefer `--socket`: a loopback port is open to every process and user on the
  machine, which is acceptable only on a computer that only you use. Never
  open the port in a firewall.
- `--identity-header` makes Wi refuse requests the proxy did not sign in, and
  shows whose browser tab controls an agent.

### Keep it running

- **Simply:** run `wi web` in a terminal or tmux window. Commands start the
  daemon on demand, and a newer `wi` replaces an older daemon automatically.
  This suits a workstation you use directly.
- **As services:** on an always-on machine, let systemd (or launchd) own both
  the daemon and `wi web`. Set `[daemon] managed = true` in `config.toml`, so
  that no `wi` command starts or replaces the supervised daemon, and run both
  with `KillMode=process`, so restarts leave running agents alone. The
  [web chat guide](docs/src/content/docs/guides/web-chat.md#run-as-a-service)
  has the unit files.

Stopping `wi web` or the daemon never stops running agents.

## Requirements

- Linux (the primary target) or macOS
- Go 1.24 or newer
- Git
- A coding agent: [Pi](https://pi.dev) (the default), Claude Code, Codex, or Antigravity
- tmux for interactive TUI runtimes
- fzf 0.71+ for the optional `wi switch` picker and `@` file mentions in `wi web`
- Node.js 24+ and npm to build the `wi web` client from source (not to run it)

Headless runtimes do not require tmux or fzf.

## Tmux bindings

The [tmux guide](https://regb.github.io/workitem/guides/tmux/) is the canonical binding recipe for navigation, the picker, and the optional prompt-only creation popup. The popup uses Pi to generate a title before calling Wi; plain `wi new` does not generate titles, except for an item created from a prompt template without one.

## Development

```bash
go test ./...
go test -race -count=1 ./...
go vet ./...
```

The Astro documentation site lives in `docs/`:

```bash
cd docs
npm ci
npm run check
npm run build
npm run test:site
```

## License

`wi` is available under the [MIT License](LICENSE).
