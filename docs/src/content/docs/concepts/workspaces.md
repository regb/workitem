---
title: Workspaces
description: Learn how Wi assigns managed Git worktrees and preserves task branches.
---

A workspace is a Git checkout claim, not a tmux session or an agent process. All new items use managed slots from a [registered repository](../repositories/).

The checkout specification records the implementation branch and materialization policy. A nullable claim records the current assignment, including its path and identity. Release clears the claim but preserves the specification and last claim generation. Every later assignment receives a new identity and higher generation, even when reusing a directory. The agent and its terminal bind to that assignment, so an agent left over from an earlier claim cannot act on the new one.

## Additional Git worktrees

You can create additional Git worktrees sharing the owned repository. Keep them outside Wi\'s reserved `worktrees/<repository-id>/slot-*` namespace. Git registration alone does not make a checkout a Wi workspace.

Wi does not adopt those external checkouts, inspect their in-progress Git operations, synchronize their files, or prune their stale registrations. A missing review checkout or an unrelated external rebase does not block repository synchronization or item merging. Wi still checks its own slots, including warm slots without an active claim.

Shared Git refs still require protection. Wi will not advance the integration branch while it is checked out anywhere. It also refuses to merge into an explicitly selected branch checked out in an external worktree, rather than changing that checkout behind your back. Manage those checkouts with Git yourself.

## Managed slots

Creation records the repository ID, implementation branch, and created-from commit, but leaves the checkout absent:

```bash
wi new --title "Add pagination"
wi workspace status add-pagination
wi start add-pagination
```

Run these creation commands inside an existing item, or add `--repo NAME`. Starting work assigns a reusable worktree slot. If the task branch does not yet exist, Wi creates it at the recorded starting commit. Later materializations use the existing task branch tip, not the original base.

You can ensure a workspace without starting an agent:

```bash
wi workspace ensure add-pagination
wi workspace release add-pagination
```

Release refuses while the item's agent runs in the checkout. It also requires a clean worktree: uncommitted changes are refused. The slot directory is retained for reuse, and the task branch survives release. A clean checkout left on another branch is released too, since nothing is lost; see [Branch divergence](#branch-divergence).

`wi workspace release --destroy` (and `wi shelve --destroy`, `wi close --destroy`) destroys the slot instead: uncommitted changes are first committed to the item's branch, so a dirty worktree is no reason to refuse (unless the checkout is on another branch: Wi commits only to the item's branch), then the worktree is removed with everything in it, kept paths included. The item's next claim adds a new worktree from the store.

### What the item left running

Releasing a worktree (also through shelve and close) ends the processes the item's agent, setup and `wi` commands left running on the host, such as a development server started in the background. Wi asks them to stop, kills what remains after three seconds, and names what it ended in a warning: `ended processes the item left running: node (2)`. One it cannot end is a warning too; the release goes ahead.

Wi recognizes these processes by `WI_CLAIM_ID`, a variable it sets for the agent and those commands and which everything they start inherits. It never goes by working directory. So:

- Your own terminals and editors are untouched, wherever they are open: they do not get the variable, in the item's shell windows either.
- Other items are untouched, including those this item's agent started through `wi`: each has its own claim. The daemon, `wi web`, and tmux servers with everything in their panes are spared too, even when the agent started them.
- Anything else the agent started is ended, including a helper others came to share, such as a build daemon.
- A process that cleared its environment is not found. macOS also hides the environment of Apple's own programs (`/bin/sh`, `/usr/bin/tail`): one is ended only if its parent, or another process of its process group, is recognized.

### Reusing a slot

A released slot stays warm for the next item of the same repository. Each claim of a warm slot cleans its checkout first: it runs `git reset --hard`, then `git clean -ffdx`, which removes everything Git does not track, ignored files included, except the paths the repository keeps, and then moves to the item's branch. Cleaning comes first, so a file the previous item left where the new branch tracks one does not stop the switch. A slot with changes to tracked files is someone's work: it is skipped, never cleaned. Nothing untracked of the previous item survives unless the repository lists it.

A repository names the paths to keep in its checked-in `.config/wi.toml`, under the `[workspace]` table, not at the top level:

```toml
[workspace]
keep = ["node_modules", ".direnv"]
```

Wi reads this file from the repository's integration branch in its owned store, never from the slot or the item's branch, so an item cannot widen what survives for the next one. Each entry is a plain path relative to the checkout root: no wildcards, no `..`, nothing inside `.git`, at most 64 entries. A trailing `/` is ignored. A list that breaks these rules is refused, and so is the claim of a warm slot, until the file is fixed. A repository without the file keeps nothing.

The claim reports what it removed: a warning on the claim (`wi workspace ensure`, `wi start`), a line at the top of the setup log, the claim's `reuse` field in the API, and `Reused slot:` in `wi show`. Repository files and the setup command then run as for a new slot, with `WI_SLOT_REUSED=1`.

This changed: before, a reused worktree kept its untracked and ignored files, so a `node_modules` or `target` directory survived by accident. List what a repository relies on in `keep`, or let setup rebuild it.

Cleaning touches only the checkout. What a tool keeps outside it (in the home directory or a cache such as `~/.cache`) serves every item that uses the slot, as on your own machine.

Sandbox, container and VM slots are reused the same way: every driver whose slots persist and can be stopped reuses them, with no profile setting, and any other driver makes a new one for each claim. Release keeps the slot, stopped, and a later claim takes it warm: what still runs in it is stopped, Wi's files for the previous item (its conversation's copy, runtime files) are removed, and the checkout is cleaned as above. A clone keeps only its Git objects: its refs, configuration and hooks are made afresh, so nothing a previous agent set in Git runs for the next item. A warm slot serves only items of the same repository, placement profile and [named environment](#named-environments) (at the same revision), and a slot made from other driver settings is destroyed rather than reused. Its home directory and caches carry over: reuse is for items you trust alike. See [Placements and slot drivers](https://github.com/regb/workitem/blob/main/docs/slot-drivers.md#slot-reuse).

Before a claim takes a warm slot, Wi checks that it can still write there: in the slot's root, and in a clone's checkout and Git directory (a worktree's directory and its Git directory). A slot that fails, such as a VM whose filesystem went read-only when the host disk filled up, is destroyed, and the claim gets a new one with a warning that says why.

### How many slots stay warm

Each placement profile keeps at most its **warm limit** of released slots warm for each repository: 4 unless the profile sets another with `--warm-limit N` (0 keeps none). A release beyond it destroys its slot instead of keeping it, with a warning, so warm slots do not stay at the peak of a burst of parallel work. Worktrees count per repository, whichever profile released them. The warm limit never refuses a claim; that is the separate pool limit (`--pool-limit N`), which counts every slot of a profile, claimed or warm, and refuses a claim beyond it.

### When the disk fills up

The daemon watches the free space of the disks holding Wi's data and your home directory, where container and VM drivers keep their disk images. Under 5% free (at most 10 GB), it logs a warning once, `wi daemon doctor` and `wi daemon status` report it, and a claim, release or slot operation that fails says so first: `the host disk is nearly full (3.0 GB free …); …`. A slot operation that fails because a filesystem is full or read-only names the slot and the likely cause, whatever the free space. Free space, then destroy a broken slot with `wi workspace release --destroy`; a warm one is destroyed by the next claim that finds it broken.

## Placements

A **placement profile** says where an item's checkout and agent run. The built-in `local` profile is the default: a reusable worktree on your machine, with no isolation, as described above. Other profiles select another slot driver:

| Driver | Runs | Isolation |
| --- | --- | --- |
| `host` | A Wi-owned worktree sharing the repository store | none |
| `seatbelt` (macOS), `bwrap` (Linux) | The item's own clone, inside a process sandbox on this machine | process |
| `ssh` | The item's own clone, on another machine reached over SSH | none |
| `docker`, `apple` (macOS) | The item's own clone, inside a container or a lightweight VM | container, vm |
| `kubernetes` | The item's own clone, in a pod of a Kubernetes cluster | container |
| A configured executable | Wherever the operator's driver puts it | what it declares |

```bash
wi placement drivers
wi placement drivers seatbelt
wi placement profile add sandboxed --driver seatbelt --checkout-mode clone --isolation process --set dir=/Users/me/.wi-slots
wi placement doctor sandboxed
wi new --place sandboxed --title "Try the untrusted patch" --start
wi placement default sandboxed --repo project
```

An item takes its placement from `--place`, else from the agent delegating it, else from its repository's default, else from the installation's (`wi placement default PROFILE --installation`), else `local`. After the item's first checkout, only `wi move` changes it. An agent cannot place work in less isolation than its own.

A sandboxed, container or VM slot holds a clone with no remote; Wi exchanges commits with the store as checked bundles. Its agent reaches that clone, a private home, its own credential and the daemon's socket, the files and executables the profile grants, and the network the profile allows (`https` by default, `outbound` or `none`). It does not reach the rest of your home directory, Wi's data, or other items' checkouts and credentials. This is what turns [access levels](../access/#access-is-not-isolation) into a boundary.

The sandbox protects your machine from the agent, not what you put inside it: repository files such as a `.env` are copied into the slot, and with `https` anything the agent can read can leave. `wi placement doctor` checks a profile in a throwaway slot. See [Placements and slot drivers](https://github.com/regb/workitem/blob/main/docs/slot-drivers.md) for settings, the driver protocol and the full list of limits.

### Moving to another placement

`wi move ITEM --place PROFILE` (**Placement** in the web client's item details) moves an item, for example from a worktree on your machine to a container, or back:

```bash
wi move add-pagination --place box
```

The idle agent stops, its slot is released, a slot on the new placement is claimed and set up, and the agent resumes the same conversation there, in the terminal or headless as it ran before. You, or an agent with control of the item and use of the profile, may do it; an agent cannot move an item to a weaker isolation. The agent's account needs a login on the new placement.

- The branch goes along, and so do uncommitted changes, new files included. What was staged comes back unstaged.
- Ignored files, such as installed dependencies and build outputs, stay behind, even those the repository lists under `[workspace] keep`: that list is for reusing a slot, not for moving out of one. Setup runs again.
- Moving out of a sandbox or container to a placement without isolation, such as `local`, brings the files made there to your machine, where setup and the agent then run with your user's access. Look at the changes first if you do not trust what ran in the slot.
- A busy agent refuses the move. `--force` aborts its turn. It also leaves a container, VM or remote slot that cannot be reached: the item then takes along its work as of that slot's last export.
- A checkout on another branch than the item's refuses the move: switch back first.

A move that fails once the item left its slot loses nothing. The item is on the new placement without a slot: start it to try again, or move it back. Its uncommitted changes wait in the store for its next checkout. If they no longer apply because the branch changed meanwhile, they stay in the store and a warning names their commit.

### When a slot is lost

A Kubernetes cluster may evict a pod at any time. The item then shows its agent as stopped, with the cluster's reason. Send the agent a message, or start it again: it gets a new pod with the item's branch and its conversation, and is told what happened.

Work that had not reached Wi is lost. Wi takes an item's commits and changes at the end of each turn, so this is at most the turn under way. Changes that were not committed are not put back in the new checkout; Wi names the commit where it keeps those of the last turn.

Slots of the other drivers stay when their machine is away, and Wi waits for them.

### A placement profile is a trust level

Placement profiles whose slots are sandboxes, containers or VMs are isolated from each other and from your machine. Profiles without isolation are not: `local` works as you, and `ssh` as its account on the remote machine, so two `ssh` profiles for the same account can read each other's checkouts, logins and secrets. Give each trust level an account of its own there.

Wi does not isolate the items placed with the same profile from one another. Items that share a profile:

- **may use the same slot, one after another.** When an item takes a slot another one released, Wi resets and cleans the checkout and removes the previous item's conversation and processes. Everything else stays: the home directory, caches, tool configuration. What one item left there, the next one uses.
- **use the same agent login**, which the profile's slots share.
- **get the same profile variables and secrets.**

So place work with the same profile only when you would trust each item with what the others leave behind and with the profile's credentials. Work of another trust level, such as reviewing changes from outside contributors, belongs in a profile of its own, with isolation or with an account of its own.

Within a profile Wi still keeps each item's identity apart: an item's agent acts through the API only as that item, with that item's access. In an isolated placement (a sandbox, a container, a VM) a slot also holds only its own item's branches and conversation. In `local`, which has no isolation, it does not: a worktree shares the repository's store, so every branch is visible, and an agent can read other conversations on disk.

Reuse is a convenience between cooperating items, not a defence between hostile ones. When an item misbehaved, recreate its slot rather than hand it on, and destroy the profile's warm slots if you no longer trust them. An item's work is not lost: its branch is in the repository store.

| Need | Command |
| --- | --- |
| This item's slot went bad; keep the item | `wi workspace release --destroy ITEM` (stop its agent first): its uncommitted changes are committed to its branch, the slot is destroyed, and the item gets a new one at its next claim |
| Do not hand this slot to anyone else | `wi shelve --destroy ITEM` or `wi close --destroy ITEM`; or create the item with `wi new --fresh-slot`, which never takes a warm slot and destroys its own when released |
| Start the whole profile from nothing | `wi placement collect --profile NAME [--repo REPO]` destroys the profile's warm slots, of one repository with `--repo`; `local` names the worktrees no item holds |

What destroying a slot removes depends on its kind: a worktree with its kept paths (not your home directory or caches, which are your machine's), a sandbox's directory with its clone and private home (not what the profile grants outside it), a container or VM with its filesystem (not a mounted login directory). Without `--profile`, `wi placement collect` keeps warm slots and destroys only orphans, slots no item holds and no profile's pool keeps.

## Repository files and setup

Some files a checkout needs are deliberately not in Git, such as a `.env`. Wi keeps them per repository instead, at the path they take in a checkout:

```bash
wi repo files add .env                       # from the current directory
wi repo files add biskoui certs/dev.pem --from ~/certs/biskoui.pem
wi repo files list
```

`wi repo files add` reads the file on the client and sends its content to the daemon. Adding or removing a file updates the repository's checkouts at once where it can: `wi repo files remove` deletes unedited copies from checkouts that no item claims, while a claimed checkout keeps its copy until its next claim, still ignored by Git. A copy edited since it was placed is never deleted; Wi reports it instead.

Every new checkout claim is set up before an agent starts in it:

1. The repository files are copied to their paths, replacing what a reused slot held there. A file the branch tracks at the same path wins: the copy is skipped with a warning. Copies of files since removed are deleted unless they were edited. Wi lists the files in the owned store's `info/exclude`, which every worktree reads, so Git ignores them without any `.gitignore` change.
2. The setup command runs in the checkout with `/bin/sh`, if one is configured.

The setup command is the repository setting `plugins.setup.run`. A repository may also declare one in its checked-in `.config/wi.toml`, read from its default branch so a branch cannot change it; it runs only once the operator sets `plugins.setup.trust` to `always`:

```toml
[workspace.setup]
run = "script/setup"
```

```bash
wi repo settings set biskoui plugins.setup.run 'npm install'
wi repo settings set biskoui plugins.setup.trust always
```

The command runs without the direnv environment, since it may create files an `.envrc` needs. It gets `WI_ID`, `WI_WORKTREE`, `WI_REPOSITORY_ID`, `WI_SLOT`, `WI_SLOT_REUSED` (`1` when another claim used the slot before), and `WI_FILES`, a private copy of every repository file that lives only for the run. List files that should not be copied automatically in `plugins.files.skip`; setup can still copy or transform them from `$WI_FILES`. It must finish within `plugins.setup.timeout_seconds` (600 by default). Its output goes to a log under XDG state, and `wi workspace status` shows the outcome.

Setup runs once per claim; resuming an agent on the same claim does not repeat it. The daemon runs it as a job (`setup_workspace`), which keeps going if the command that started it is interrupted, and reports its phase and the end of its log; `wi web` shows them while a checkout is being set up. Setup runs without holding the item's lock, so the item stays usable while it runs. If it fails, the item stays active with its checkout claimed and no agent starts; its worktree shows as a problem, so the item rises in attention until setup is retried. Fix the cause and run `wi workspace setup`, which repeats setup and refuses while an agent runs in the checkout. `wi start`, `wi resume` and `wi reopen` accept `--skip-setup` to start the agent without setting up a new claim.

## Environments

An environment is a set of variables the daemon keeps, rather than a file, and sets for the processes it starts for an item: its agent (TUI and headless), setup commands, `wi run` commands and terminals. An item gets up to three, from least to most specific:

- the environment of its placement profile (`wi env ... --place PROFILE`), pinned on each claim when it is made;
- its repository's default environment (`wi env ...`), which every item of the repository gets;
- the named environment it was given (`wi env ... --env NAME`), if any.

A more specific one wins for each variable, values and secrets alike. The agent's account applies last.

```bash
wi env set DATABASE_URL=postgres://localhost/app PORT=8080   # the repository's default
wi env show                 # values hidden; --show-values prints them
wi env unset PORT
wi env set GH_TOKEN --secret github        # refers to a stored secret
wi env set --place box GH_CONFIG_DIR=/home/wi/.config/gh

wi env create deploy --description "production deploys"
wi env set --env deploy FLY_API_TOKEN --secret fly-deploy
wi env list                 # the default and named environments, with the items holding them
wi new --title "Ship 1.4" --env deploy --place box
```

Variables are passed to the process as it starts, never written to a file, so they work the same wherever the checkout runs; a project that needs a `.env` on disk can write one in its setup command. Common `.env` loaders leave variables that are already set alone, so these take precedence over a committed `.env`. Changes apply to processes started afterwards; `wi agent runtime restart` restarts an idle agent with them. Values may be secrets: history records which keys changed, never values. `WI_*` names, `TMUX` and `TMUX_PANE` are reserved. Changing environments is the operator's.

A variable can refer to a secret the daemon stores (`wi secret set NAME`, from standard input) instead of holding a value: `wi env set KEY --secret NAME`. The record keeps only the secret's name, and `show` prints `KEY -> secret NAME`. The value is read as an agent runtime, a setup command or a command run in the checkout starts, and goes only into that process's environment: never into the item's tmux session, a command line, an API response or wi web, which shows such a variable read-only. A start whose secret is not set fails with a failed precondition naming the variable and the secret. Setting a plain value on the key replaces the reference.

### Named environments

A named environment is for access only some items should have, such as a deploy token. An item is given one when it is created (`wi new --env NAME`, or a template's `environment:` frontmatter), or later with `wi edit --env NAME` (or `--no-env`) while its agent is stopped. An item holding a container or VM slot must be shelved first, since its slot may keep what the agent was given. `wi show` and wi web name the environment and who chose it, and each agent start records it in the item's events (`environment.delivered`), with its revision and the names of its secrets, never their values.

Giving an environment to an item is a person's, or an agent's granted write on it: `wi access grant --item ITEM --on-env NAME --level write`. Another item's agent needs that grant too to work in, or drive, an item that holds the environment; its own item aside. An agent can read the variables of the environment its own item holds.

An environment works on any placement, with secrets or without: wi checks no isolation when it is given or when an item's processes start.

An environment says what an agent is handed, not what it can reach. An agent on a placement without isolation, such as `local`, runs as your user and can read the secrets wi stores on disk, whatever environment it was given. To keep a secret from an agent, run that agent on an isolated placement.

`wi env remove` refuses an environment an open item holds. It deletes the access granted on the environment and takes it away from closed items, so another environment created later under its name starts afresh.

### Where the rest of the environment comes from

The daemon starts agents and setup commands, so they never inherit the shell that ran a `wi` command. A headless agent's environment starts from the daemon's own; a TUI agent's starts from the tmux server's global environment when a server is running, and otherwise from the daemon's. Wi removes inherited direnv state, `WI_*` context, `TMUX` and `TMUX_PANE`, adds the item's environments, runs plugin hooks such as direnv's, which may build on them (an `.envrc` that reads `$PORT` sees the environment's), sets the environments' variables again over what the hooks changed, and puts the directory of the daemon's `wi` executable first on `PATH`. What the daemon itself starts with is described in [Daemon startup environment](../../reference/configuration/#daemon-startup-environment): set a variable there, or in an environment, rather than in the shell you run `wi` from.

## Branch divergence

Checking out another branch or detaching HEAD in an assigned slot is reported as `changed`, with branch-divergence details. Inspection, navigation, and agent access remain available. Wi does not automatically switch branches to repair divergence.

What reads or writes the item's branch through the checkout still requires it: a merge's capture, a review revision, saving a file through Wi, and committing changes (`wi workspace commit`, `close --commit-changes`, `--destroy`). They refuse with the fix, `git checkout <item branch>` in the checkout.

Releasing does not, so shelve and close go ahead as long as nothing would be lost. This is the usual state after an agent opens a pull request from a branch of its own:

- **Worktree slot.** A clean checkout on another branch is released as usual: its branches live in the shared store, so a warning only names the branch, such as `checkout was on regb/ownership-docs, not the item's branch wi/…; its commits stay on that branch`. A detached HEAD whose commits no branch, tag, remote-tracking ref or pin reaches is kept under the private ref `refs/wi/kept/<item ID>/<commit>`, and the warning names it.
- **Clone slot** (sandbox, container, VM). The other branch's commits exist only in the clone. Release copies the tip of the branch (or the detached HEAD) into the store as a checked bundle, the way [a base commit is copied](../repositories/#select-a-starting-commit), keeps it under its pin ref `refs/wi/pins/<commit>`, and says so. The clone's own item branch, if it holds commits it never exported that nothing else keeps, is pinned the same way. The item's branch does not move. A commit the store already reaches is not copied again.
- **Uncommitted changes** are still refused, on any branch: commit or stash them, or check out the item's branch and commit them there.

The next claim of the warm slot cleans it and moves it to its own item's branch, as for any warm slot.

## Starting commit versus current progress

Without `--base`, creation records the upstream branch head, or the upstream item's immutable starting commit if its branch does not exist. Same-repository delegations default to their calling agent's item as upstream. With no recorded upstream, creation uses the integration branch, following its remote when configured. Pass `--no-upstream` for independent work or an explicit contextual base such as `HEAD` to override only the starting commit. See [Starting commits](../repositories/#select-a-starting-commit) for fail-closed resolution rules.

The database retains immutable provenance and the task branch name. The Git branch ref, not the database or slot occupancy, records the latest committed task tip. Dirty files belong to the assigned worktree and are not implicitly copied to another item. `wi workspace commit --message TEXT` commits them to the item's branch, and `--amend` folds them into its last commit, or with a message rewords it; only a commit of the item's own is amended, never one its upstream already has, such as its starting commit. Either works beside an idle agent, and waits for a busy one to finish its turn.

## Workspace status

Worktree observation is separate from agent activity:

```bash
wi workspace status add-pagination
wi agent status add-pagination
wi list
```

An idle agent may leave changes for review; a busy agent may have a clean checkout. Lifecycle changes alone do not release either resource.
