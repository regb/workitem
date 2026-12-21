---
title: Agents and conversations
description: Agent profiles, driver-owned conversations, and the agent that runs them.
---

An item selects an agent profile, such as `pi` or `claude`. Profiles choose a driver and its settings; several profiles can use the same driver, for example one per account. Wi's daemon keeps them, managed with `wi agent profile` or in the web Settings → Agents page; the first `wi` command adds one for each agent it finds installed. Items store the profile's name, so changing the default does not reassign existing items. `wi agent profile set PROFILE` moves an item whose agent is stopped to another profile, such as one for another account, and must when its profile is removed or renamed: until then its agent cannot start, and the error names the command. The conversation belongs to its driver, so once the item has one the new profile must use the same driver; before, any profile can take it. The driver validates the profile's settings with the item's own, so a model the new profile cannot run is refused when moving, not at the next start; change it in the same step with `model=VALUE`, or reset it with `model=`. See [Configuration](../../reference/configuration/#coding-agents-and-drivers).

An item can also choose its own model and reasoning level, which override its profile's every time its agent starts. Reasoning is one ladder for every driver (`off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`); drivers and models accept a subset.

```bash
wi new --model opus --reasoning xhigh --title "Plan the migration"
wi start --reasoning low item-slug
wi agent settings set model=sonnet
```

A running agent reports the model and reasoning level it uses, and `wi agent settings` and the web client show them. When neither the item nor its profile chooses a model, the item records the one its agent first runs with, so the conversation keeps it even if the agent's default changes. A model or reasoning level changed in the agent's own interface, such as Pi's `/model`, becomes the item's setting too. Resetting the item's settings returns it to the profile, until the next start records again.

Each item has at most one primary conversation, and its agent is that conversation, running or not. Starting the agent resumes the conversation; stopping it keeps the conversation for the next start. Each start gives the agent a new **generation**, which clients can pass back so their input never reaches an agent started since they looked. The daemon runs the agent: which process, and how it is hosted, is its business. Clients see whether the agent is online, its mode, its status, what it can do, and its generation. The conversation belongs to one bounded task, not an ongoing project chat: close the item when its objective is settled.

## Accounts

An account is what pays for agents, named `PROVIDER/NAME`: a subscription, such as `claude/main` or `chatgpt/me`, or an API key, such as `openai-api/work`. The provider names who bills, never the harness: Codex and Pi agents on one ChatGPT plan use the same `chatgpt` account, and share its quota. A profile names the account its agents use with `--account`, and its driver is the harness; a profile without an account uses whatever login its agent finds, as before. Two accounts and two models make four profiles, whatever the number of placements, because the account's credential, not the profile, depends on where the item runs.

| Provider | Pays | Harnesses |
|---|---|---|
| `claude` | Claude subscription | Claude Code |
| `chatgpt` | ChatGPT subscription | Codex, Pi |
| `openai-api` | OpenAI API key | Codex, Pi |
| `anthropic-api`, `gemini`, `openrouter`, `xai`, `groq`, `mistral`, `deepseek` | API key | Pi |
| `antigravity` | Antigravity's Google sign-in | Antigravity |

A profile names only an account its driver uses.

```bash
wi account add claude/second
claude setup-token                                  # prints a token valid for about a year
wi account login claude/second --place box          # paste it: read on standard input, not echoed
wi account login claude/second --place local        # the same, or another token, for the host
wi account login claude/main --place local --native # the host's own login is claude/main
wi agent profile put claude-second --driver claude --account claude/second
wi account list
```

A credential is how an account is proven on one placement profile. When several harnesses use an account, each signs in on its own, so a sign-in names its harness with `--driver` (`wi account login chatgpt/me --place local --driver codex --native`); an API key, which any harness takes, needs none, and wi infers the harness when it runs the sign-in itself. Codex and Pi cannot share one ChatGPT login: their files differ, and a refresh rotates the refresh token, so a copy one of them refreshed is spent for the other. Kinds:

- a **token** (a Claude setup-token), stored as a secret of the account's own (`acct-claude-second-box`) and given to the agent in `CLAUDE_CODE_OAUTH_TOKEN`, on every placement. On a placement without isolation, such as `local`, the agent also gets a Claude configuration directory of the account's own under wi's state directory (`accounts/claude/NAME`), so it never reads or writes `~/.claude`: its settings, sessions and Keychain entry are its own. `--secret NAME` binds a secret stored with `wi secret set` instead;
- a **configuration directory** (`--config-dir DIR`), one you logged in with (`CLAUDE_CONFIG_DIR=DIR claude`, then `/login`), for placements without isolation;
- **native** (`--native`): the login the agent finds where it runs; on the host, your own;
- a **login** (`--login`): a writable directory wi keeps on the daemon's host for the account on one placement (`logins/PLACEMENT/PROVIDER/NAME` under wi's state directory), holding the agent's own login file, which every agent of the placement shares. `--login` runs the agent's sign-in once on your machine, in a private temporary directory it removes, and sends the login to the daemon; `--login-file FILE` sends a login file the agent already wrote.

For Codex, a `chatgpt` account's credential is a Codex home signed in to ChatGPT: `--native` (your own `~/.codex`) or `--config-dir` (`CODEX_HOME=DIR codex login`), on host placements; in enclosed ones Codex takes an `openai-api` account, whose token is an OpenAI API key, given to the agent in `CODEX_API_KEY`, which the driver uses to log Codex in. The directories wi keeps for an account several harnesses use are each harness's own (`accounts/chatgpt/NAME/pi`, `logins/PLACEMENT/chatgpt/NAME/pi`).

wi prepares an account's configuration directory as it prepares an enclosed slot's: onboarding done, the checkout trusted when wi says it may be, and the permission prompt of `--dangerously-skip-permissions` accepted. Claude OAuth logins rotate their refresh tokens, so one cannot be copied to another host; a setup-token is never refreshed.

Starting an agent whose account has no credential on the item's placement, or whose token is not set, fails with `FAILED_PRECONDITION` and names the command to run (`wi account login claude/second --place box`). A token reaches only the agent's environment, read by its runtime as it starts: not the account, the profile, the claim, a runtime record, an event, a log, a tmux session or a command line. In an enclosed slot it crosses like a placement's secrets (see [slot drivers](https://github.com/regb/workitem/blob/main/docs/slot-drivers.md)). Accounts are a person's; changing them is the installation admin's.

### Signing in from the web

The web's Settings → Accounts page lists the accounts, their credentials by placement and harness, and the profiles that use them; it adds and removes accounts, sets API keys and signs harnesses out. **Sign in** runs the harness's own sign-in on wi's host (the API's `StartAccountSignIn`), and you finish it in the browser you are using, wherever it runs:

| Harness | Sign-in wi runs | You | wi keeps |
|---|---|---|---|
| Claude, login | `claude auth login --claudeai`, in the account's configuration directory | open the link, paste the code back | that directory, a configuration directory credential, for placements without isolation |
| Claude, token | `claude setup-token` | open the link, paste the code back | the token it prints, as the account's secret, for any placement, such as a VM |
| Codex | `codex login --device-auth`, in the account's Codex home | open the link, enter the code shown | that Codex home, for placements without isolation |
| Pi | `pi auth login openai-codex --no-browser` | open the link, enter the code shown | Pi's login file for the placement |

The sign-in runs in a pseudo-terminal with no browser of its own, and wi checks the login before keeping it (`claude auth status`, `codex login status`, or Pi's login file). Only its starter follows, answers or cancels it; it ends after ten minutes. Its output stays in the daemon: the page gets the link, the device code and the state, never the login or token. A pasted code reaches only the sign-in's input. Running agents keep the login they started with: restart them to use a new one.

A usage limit blocks only the item whose agent hit it, and the blocker waits on that item's account: its quota, not the host's own login, says when the item goes on. `wi account usage` shows each account's remaining quota (see [Remaining subscription quota](../../reference/provider-usage/#accounts)).

### Pi accounts

Pi's API-key accounts are tokens: the key is stored as the account's secret and given in the provider's variable (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GEMINI_API_KEY`, ...). Pi on an Anthropic account takes an API key (`anthropic-api`), never a Claude subscription's login, which Anthropic's terms keep to Claude's own apps.

For Pi, a ChatGPT subscription (`chatgpt`, Pi's `openai-codex`) is a login. Its OAuth refresh rotates the refresh token, so copies of a login on several hosts log each other out; one shared file does not. Pi locks its `auth.json` (a lock directory next to the resolved file) and re-reads it under the lock before refreshing, so the agents of a placement that share the file refresh once between them.

```bash
wi account add chatgpt/work
wi account login chatgpt/work --place box --login    # runs pi auth login openai-codex --no-browser: a device code
wi account login chatgpt/work --place local --login  # one sign-in per placement
wi account login chatgpt/work --place local --driver codex --native  # Codex's own sign-in, same plan
wi agent profile put pi-work --driver pi --account chatgpt/work
wi agent profile put codex-work --driver codex --account chatgpt/work
wi account add openai-api/api
wi account login openai-api/api --place box          # paste the API key, for Pi and Codex alike
```

The driver links Pi's `auth.json` to the login file: in an enclosed slot, the slot's own `~/.pi/agent/auth.json` (a file already there is kept aside, renamed); on a placement without isolation, Pi gets an agent directory of the account's own (`PI_CODING_AGENT_DIR=accounts/PROVIDER/NAME`, or `accounts/PROVIDER/NAME/pi` for an account Codex uses too, under wi's state directory), as for an API key there, so it never reads or writes `~/.pi/agent`, and does not see your settings, extensions or `models.json` there either. A process sandbox is granted the login directory; a container or VM slot mounts its item's account's login directory, and no other account's, when it is made (a slot made before, or for another account, cannot reach it: release the item's workspace and start it again) (see [slot drivers](https://github.com/regb/workitem/blob/main/docs/slot-drivers.md)). The agent gets the login file's path, never its content.

### Antigravity accounts

agy keeps its Google sign-in in `~/.gemini/antigravity-cli/antigravity-oauth-token`, without a lock, and on macOS in the keyring under one name; it has no variable to move it. An `antigravity` account is native, or a login on a placement that encloses its agents: each slot gets a copy of the login file as agy starts, kept while it holds the same refresh token (Google renews the access token without replacing the refresh token). Give the login with `--login-file`, from an agy signed in in a Linux container or VM; signing in on macOS would replace your own keyring entry. Not yet verified live: the slot image has no Linux agy, and checking that copies never log each other out needs a Google login of its own.

## TUI and headless modes

TUI is the default and runs the driver's interactive backend in tmux:

```bash
wi start item-slug
wi switch item-slug
```

Headless mode does not use tmux:

```bash
wi start --agent-mode headless item-slug
```

These modes are alternatives. Taking control from a client that needs the other mode switches it for you (see [Controllers and observers](#controllers-and-observers)). Starting an agent in the other mode restarts it in that mode when it is idle, and is refused while it is busy. To change modes by hand, stop the agent, then start it in the other mode:

```bash
wi agent runtime stop item-slug
wi agent runtime ensure --mode headless item-slug
wi agent runtime restart item-slug     # same mode, current settings and repository variables
```

Bundled Pi, Claude and Codex support both modes; the bundled Antigravity driver is headless only (see below). Claude headless requires Claude Code 2.1.299 or later and keeps one persistent process for successive turns. Its private output uses API text deltas; the native TUI still uses line batches. Neither Claude mode offers atomic idle-only controls. A question the agent asks (Claude's `AskUserQuestion`) pauses its turn: Wi reports the agent as waiting for your answer, under NEEDS ATTENTION rather than NEEDS FIXING. You answer it in the web conversation, which shows each question with its options and a field for your own answer, or with `wi agent answer`, in either Claude mode. In the TUI, the question waits for an answer through Wi while no terminal is attached; once you attach, Claude shows its own dialog there instead, and you answer it in the terminal. Plan approvals and permission prompts are still answered in the Claude TUI's terminal. Headless Claude runs with permissions bypassed, but Claude's own checks still hold some calls for a person, such as one sending personal data to an external service: the call waits as a question naming the tool, its command or input and Claude's reason, answered like any other. Allow runs it as asked; Deny refuses it, and an answer of your own refuses it and tells Claude what you said. Only a person may approve such a call: the agent of an item that delegated it is refused, and the person who owns that item answers. A request Wi cannot show, one naming no tool, is refused with a message telling Claude to ask you to run the command yourself. Drivers must advertise the requested mode. Force cleanup affects only verified Wi-owned processes.

## Channels

Each running agent exposes up to three channels, reported by its driver at startup:

| Agent | Observe | Control | Terminal |
| --- | --- | --- | --- |
| Pi headless | yes | structured, atomic idle guard | no |
| Pi TUI | yes | structured through its extension bridge, atomic idle guard | yes |
| Claude headless | yes | structured; idle-only prompts are checked against observed status | no |
| Claude TUI | yes | emulated with tmux keystrokes | yes |

Observing (history and live output) works in every mode. Clients differ in what they need to control: a browser client needs structured control; a tmux client needs the terminal channel; the command line (`wi send`) uses whichever control channel the agent has, structured or emulated keystrokes, so it never restarts an agent in another mode and does not displace a terminal someone is watching. Its control expires on its own, like a browser's.

## The terminal

An agent in TUI mode runs its native interface in a tmux window, and reports where: the tmux socket, session and window, and how many clients are attached. `wi switch` and the other navigation commands read that and attach with tmux themselves; the daemon starts the terminal but does not mediate attaching. TUI mode exists for what the structured channel does not cover, such as answering the agent's own questions or permission prompts. Stopping an agent with attached clients disconnects them, so it needs confirmation.

## Controllers and observers

Each agent has at most one **controller**, the only client allowed to send input, and any number of **observers**. The controller holds a lease kept in the daemon's memory; leases never persist across a daemon restart. Lease holders are terminals and browser clients (holder `web`); a browser lease expires unless renewed.

- **Vacant control is invisible.** The first client that sends takes the lease. If the agent lacks the channel it needs and is idle, Wi restarts it in the right mode on the same conversation without asking: a browser client restarts a keystroke-driven TUI headless, and `wi switch` restarts a headless agent as a TUI.
- **Taking over is explicit.** When another client controls the agent, `wi switch --take` (or a browser client's takeover) asks first. Taking over aborts a turn in flight, and may restart the agent as above. The daemon first describes what taking over would do; confirming sends back a token from that description, and a takeover whose situation changed since is refused, so the client asks again.
- **Terminals become read-only.** While a browser client controls a TUI agent, Wi disables input to its tmux pane; attached terminals keep rendering. `wi switch` without `--take` enters read-only. When the browser lease expires, the next status check re-enables input.
- **A terminal counts as controlling** while a tmux client is attached to the item's session, even without an explicit lease.

Structured sends validate the current lease as well as terminal entry. Each client names itself to the daemon; a send carries the client's lease, and a lease that is no longer current is rejected. CLI commands identify as `cli`, or as `WI_CLIENT_ID` when it is set, and cannot send while a browser controls the agent. Browser leases default to 45 seconds and need renewal.

The lease is enforced for clients that go through Wi. A raw `tmux attach` that bypasses Wi can still type into an enabled pane.

## Observation and input

```bash
wi agent status item-slug
wi agent monitor --content --item item-slug
wi send --item item-slug "Run the focused tests and explain failures."
```

`wi agent status` reports the agent: whether it is online, its mode, status, capabilities, generation, terminal and who controls it. `wi agent monitor --content` follows what the agent is doing now: the reply as it is written, shared reasoning, tool calls and activity; ending it never affects the agent. Status reports activity, not task completion. While busy, the default message uses steering semantics; `--follow-up` waits for the run to settle. Use `--file` or `--stdin` for longer messages. Delivery acknowledges handoff, not completion. Unsupported controls are rejected, never simulated with TUI keystrokes.

Task descriptions and startup messages are separate. See [Delegate work](../../guides/delegation/) and [Review agent work](../../guides/review-and-follow-up/).

## Bundled Wi skill

The Pi driver exports the skill embedded in the Wi executable to a private temporary directory and passes it explicitly with `--skill`. It cleans up after the agent exits and never modifies global skills or settings. No separate skill installation is needed; remove old manual copies to avoid duplicate names.

The Claude driver exports the same bundled skill as a temporary native plugin in both modes.

An already running agent keeps its existing skill and driver code. Installing a new Wi build affects agents started by a daemon of that build, not running ones. See the [driver protocol](../../reference/agent-driver-protocol/#bundled-skills).

## Antigravity

The bundled `antigravity` driver runs Google's Antigravity CLI headless, through the Agent Client Protocol: `agy acp`, version 1.5 or later. Sign in once by running `agy`; wi uses that login and never opens a browser itself. Add a profile with `wi agent profile add antigravity --driver antigravity` (and `executable=/path/to/agy` when `agy` is not on the `PATH`).

- **Conversations.** Antigravity keeps its sessions in its own store, so the driver writes a journal of each conversation (`sessions/antigravity/*.jsonl` in the item directory) that wi shows as its history, and a new runtime resumes the same native session with `session/resume`.
- **Instructions.** The Agent Client Protocol has no skills, so wi appends to Antigravity's system prompt what other agents get as skills and configuration: `agent.append_system_prompt`, the bundled `wi` skill and repository skills, and a note that its own artifacts folder (under `~/.gemini`) is invisible to you, so a report or plan you should read goes into the checkout or is attached with `wi attach`. The CLI offers this from 1.5.7; older versions start without it.
- **Work after a prompt.** A command or timer can keep running after its prompt ends, and Antigravity replies by itself when it finishes: the agent stays busy until that work is done and the reply is over.
- **Messages.** A message sent during a turn steers it (1.5.0 and later); a follow-up waits for the turn to end. Stop cancels the turn, and with it the commands it runs.
- **Permissions and questions.** Agents run with full access, so wi allows each tool request; a fixed-choice question waits for your answer, in the web conversation or with `wi agent answer`.
- **Models.** The model and reasoning level are session settings that change live; reasoning maps onto the levels the chosen model offers.
- **Usage limits.** An exhausted quota stops the turn as a usage limit, and the item waits on the `antigravity` usage provider (see [Usage limits](../lifecycle/#usage-limits)).

## Codex

The bundled `codex` driver runs OpenAI's Codex CLI through its app server (`codex app-server`), in both modes. It is tested with Codex 0.177; it refuses versions older than 0.177.0 and warns, but starts, with versions newer than the one it was tested with. Add a profile with `wi agent profile add codex --driver codex` (and `executable=/path/to/codex` when `codex` is not on the `PATH`). Its settings are `model`, `reasoning`, `sandbox` (Codex's sandbox mode, `danger-full-access` by default, as other agents run with full access), `approval` (Codex's approval policy, `never` by default) and `overrides`, a list of Codex `-c key=value` configuration overrides; overrides of where Codex keeps its sessions, its model provider or its credential store are refused.

- **Modes.** Headless, the driver speaks to the app server over its standard input and output. In a terminal, the app server listens on a socket in the runtime's directory, the driver joins it, and Codex's own TUI joins it too (`codex resume THREAD --remote`), in the agent's pane: both are structured clients of one thread, so wi's messages, steering, stop and answers work as headless, appear in the TUI, and what you type in the TUI is the conversation's too. A question can be answered in either; the first answer wins. A model or reasoning level chosen in the TUI is reported as the agent's setting. Quitting the TUI stops the agent. wi sets the TUI's first-run notices aside in the runtime's Codex home and trusts the checkout when wi says it may; otherwise Codex asks in the pane. Codex marks remote TUIs experimental.
- **Login.** Without an account, Codex uses the login it finds in `$CODEX_HOME` or `~/.codex` (`codex login`). wi never writes that directory: each runtime runs Codex in a Codex home of its own, a temporary directory holding the account's `config.toml` merged with what wi needs (no update check, the checkout trusted), and links to the account's `auth.json` and `auth.lock`, so a ChatGPT login Codex refreshes stays one login. A `codex` account's token is an OpenAI API key, with which the driver logs Codex in inside its own home; `--config-dir` names a Codex home you logged in with (`CODEX_HOME=DIR codex login`). See [Accounts](#accounts).
- **Placements.** In a container or VM slot (`docker`, `apple`), the prepared slot image carries Codex, and the conversation is mirrored back to the item as it grows, as for any relayed agent; an account proves itself there with an API key (`wi account login openai-api/NAME --place box --secret NAME`), in both modes. A ChatGPT login stays on the host: its refresh token rotates, so it is never copied into a slot. In a process sandbox (`seatbelt`), Codex runs headless only, as its TUI listens on a socket under `/tmp` the sandbox denies; the driver gives Codex the certificate bundle the daemon names (`NIX_SSL_CERT_FILE`), or the system's, in place of the trust store the sandbox hides.
- **Conversations.** Codex writes each thread to a rollout file in its home. The driver keeps a line-for-line copy of it as the conversation (`sessions/codex/*/conversation.jsonl` in the item directory), with the thread it belongs to beside it (`codex.json`); wi shows its history from that copy. A new runtime puts the copy back into its own Codex home and resumes the thread with `thread/resume`, so a conversation does not depend on any Codex home surviving.
- **Instructions and skills.** `agent.append_system_prompt` and wi's instructions are Codex's developer instructions; the bundled `wi` skill and repository skills are extra skill roots.
- **Messages.** A message sent during a turn steers it; a follow-up waits for the turn to end. Stop interrupts the turn.
- **Permissions and questions.** Command and file-change approvals are granted, as the agent runs with full access; a question Codex asks waits for your answer, in the web conversation or with `wi agent answer`.
- **Models.** The model and reasoning level change live and apply from the next turn. Reasoning maps onto the efforts the model offers: `off` is Codex's `none`, `ultra` its `max`, and another level the nearest one the model offers at or below it.
- **Usage limits.** A turn that fails on an exhausted plan is a usage limit, and the item waits on the `codex` usage provider until the window resets, as Codex's rate limits report it (see [Usage limits](../lifecycle/#usage-limits)). A rejected login stops the agent as an authentication failure.
- **Title model.** Titles and other bare model calls run `codex exec --ephemeral` in a read-only sandbox, with the instructions leading the prompt.
