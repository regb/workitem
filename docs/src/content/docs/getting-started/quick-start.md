---
title: Quick start
description: Create a work item, give its agent a task, and complete the work.
---

Pick one small task with an observable definition of done. This walkthrough implements and verifies API retries, then closes the completed task.

First [register a repository](../../concepts/repositories/):

```bash
wi repo add project --from /path/to/repository
```

Outside an existing Wi item, pass `--repo project` when creating work. There are two useful ways to begin: work interactively in Pi, or delegate a prompt without entering the agent session.

## Path 1: work interactively

Write enough context for a future agent to act without your current terminal history:

```bash
cat > /tmp/task.md <<'TASK'
Add retry handling to the API client.

Done when:
- transient network failures use bounded exponential backoff
- tests cover success after a retry and final failure
TASK

wi new --title "Add API retries" --repo project --desc-file /tmp/task.md
```

`wi new` prints the item ID and active slug. It creates a backlog item but no worktree, tmux session, conversation, or process.

Start the slug printed by `wi new`:

```bash
wi start add-api-retries
```

This moves the item to `active`, materializes a managed worktree, starts the primary Pi TUI, and enters its tmux session.

:::caution[Starting does not submit the description]
`wi start` starts the agent, but it does not turn `DESCRIPTION.md` into a prompt. At the Pi prompt, ask the agent to read the durable context and do the work:

```text
Read this work item's context with `wi show`. Implement the task, run the relevant tests, and report what changed.
```
:::

You can now work with Pi normally. Leave the tmux session when you want to do something else. The item, checkout, and conversation remain available.

## Path 2: delegate without attaching

To store the description and start an agent with the configured startup message:

```bash
wi new --title "Add API retries" --repo project \
  --desc-file /tmp/task.md --start --agent-mode headless
```

This creates the item, moves it to `active`, starts a headless agent, and asks the agent to read the task with `wi show`. Pass `--prompt TEXT` to start with your own message; it implies `--start` and it does not change the description. Omit `--agent-mode headless` to start an unattached TUI agent that you can enter later.

Watch the delegated item:

```bash
wi list
wi agent status add-api-retries
wi agent monitor --content --item add-api-retries
```

`wi agent monitor --content` follows the agent's reply, reasoning and tool calls as they happen; interrupt it to stop watching. These two paths are alternatives; do not create both examples with the same slug in one walkthrough. `wi resume` never sends a startup message.

The daemon sets up the checkout and starts the agent as a job, which keeps going if you interrupt the command. Control delivery means the agent accepted the prompt. It does not mean the task is complete.

## Inspect and follow up

```bash
wi show add-api-retries
wi agent status add-api-retries
wi workspace status add-api-retries
wi events add-api-retries
```

When the agent is idle, review its changes before deciding that the task is done. Each finished turn is kept as a revision of the item:

```bash
wi review diff --item add-api-retries
```

Send another message if needed:

```bash
wi send --item add-api-retries \
  "Fix the failing retry test, rerun it, and report the command and result."
```

See [Review agent work](../../guides/review-and-follow-up/) for the full review loop.

## Pause or finish

Use the operation that matches your intent:

```bash
wi wait --for "API owner answer" add-api-retries  # waiting for an external answer
wi wait --clear add-api-retries                   # back in the attention queue
wi shelve add-api-retries             # clean up and return it to backlog
```

Once the task meets its completion criteria:

```bash
wi merge --item add-api-retries
wi close add-api-retries
```

File unrelated discoveries as separate items; do not keep adding objectives to the completed retries task.

Read [Lifecycle](../../concepts/lifecycle/) before using primitive state changes for cleanup. `wi state set` changes durable state only, and refuses while the item still holds a checkout or a running agent. `shelve` and `close` coordinate cleanup.

## Where to go next

- Interactive users should read [Everyday workflow](../../guides/everyday-workflow/) and [Use tmux](../../guides/tmux/).
- For background work, read [Delegate work](../../guides/delegation/).
- Before accepting changes, read [Review agent work](../../guides/review-and-follow-up/).
- For scripts and diagnostics, use the [Command map](../../reference/commands/) and [Data and diagnostics](../../reference/data-and-diagnostics/).
