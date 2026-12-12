---
title: Delegate work
description: Hand off a bounded task without relying on the current conversation.
---

A useful handoff states the problem, evidence, constraints, and completion criteria. Keep it small enough to review as one result. These examples assume current item context; outside an item, add a registered `--repo NAME`.

## Create and delegate

```bash
wi new --desc-file audit.md --start --agent-mode headless \
  --title "Check dependency license changes"
```

Wi stores the description, activates the item, materializes a workspace, starts an unattached agent, and sends the configured startup message asking the agent to read `wi show`. The daemon does the starting as a job, so it finishes even if the command is interrupted.

Omit `--agent-mode headless` for an unattached TUI you can enter with `wi switch`. `--prompt TEXT` overrides only the startup message, not the description. Resume never sends it again.

## Merge a delegation back into its parent

An agent-created item in the same repository defaults to the delegating item as its upstream. It starts from and merges back into that item's branch. An explicit `--upstream` wins; pass `--no-upstream` for independent follow-up work that should start from and merge into the integration branch. Items created by a person, and delegations in another repository, default to the integration branch. Ownership and upstream remain separate after creation.

```bash
wi new --title "Parser changes" --desc-file parser.md --upstream orchestrator
```

When run by the orchestrator's agent, the explicit `--upstream orchestrator` above can be omitted. This child starts at the orchestrator item's branch head, or its immutable starting commit if it is still a backlog item without a branch. You can plan both in the backlog; start the orchestrator before merging into it. `wi merge --item parser-changes` merges into that branch; merging the orchestrator later brings the combined work into its own upstream. An explicit `--base` overrides the starting commit without changing the merge destination. The orchestrator's agent can merge its child into itself without an integration-branch grant. To merge its own combined work into integration, it still needs that grant or a merge request for its owner.

`wi edit --upstream ITEM-OR-BRANCH` changes the destination, and `--no-upstream` restores the integration-branch default. Taking ownership with `wi edit --owner me` leaves it unchanged. If the upstream item closes, choose another upstream before merging. See [Merge completed work](../merging/).

For a reviewed delegation, create a separate sibling reviewer with message access to the author and merge with `--approved --by REVIEWER`. The author cannot satisfy approval by creating its own reviewer delegation, even with a different label. Without `--by`, reviewers in the author's item-owner tree below the merger do not count. See [Require review approval](../merging/#require-review-approval).

## Capture now, start later

```bash
wi new --desc-file handoff.md --title "Fix stale runtime ownership"
wi start fix-stale-runtime-ownership
```

Existing-item `start` starts the agent without sending a prompt. Ask the agent to read `wi show` in the TUI, or send that instruction with `wi send`.

## Prompt-only questions

Descriptions are optional for a one-off question:

```bash
wi new --title "Investigate token refresh hangs" --start \
  --prompt "Why does token refresh sometimes hang?"
```

The prompt goes to the conversation; no description or title is inferred from it. The optional [tmux popup](../tmux/#create-from-a-prompt-popup) generates a title externally before invoking Wi.

## Corrections and separate follow-ups

```bash
wi send --follow-up --item fix-stale-runtime-ownership \
  "Also test PID reuse and report the focused test command."
wi agent monitor --content --item fix-stale-runtime-ownership
```

`--follow-up` waits for the current run to settle; `--file` accepts multiline feedback. Delivery confirms handoff, not completion.

Keep corrections within the original objective in this item. File independent discoveries as new backlog items, then finish and close the original rather than growing it indefinitely.

## When an agent creates items

An item an agent creates with `wi new`, whether you asked it to file something for later or it split off part of its work, is a delegation, owned by the agent's item. The item's page shows its open delegations above the composer, and all of them, closed ones too, in its details.

An item an agent creates is its item's, not yours: the agent delegated it, and follows it up. An agent's answer goes back to whoever asked. When the owning item's agent, or any other item's, sent the message a turn answers, its first prompt included, the end of that turn, or a question it waits on, reaches the asking agent as a notice quoting the reply or naming the question, so it can answer it, or merge and close it: agents close the items they delegated once their work is merged or no longer needed, without asking. A turn you asked for yourself, from the web, the command line or the agent's terminal, is answered to you where you asked: the owner hears nothing of it. A turn another item's agent asked for in one of your items is answered to that agent: it does not wait for you as unread, though its conversation shows it. No notice is sent for a turn the asker waits on with `wi send --wait`. A turn that answered a notice continues the work asked before it, and is reported only to the item's owner: notices travel up the ownership tree, so agents never notify each other back and forth. A delegation's agent may message the item that delegated it, its user, without a grant. Agents are told to answer by replying rather than with `wi send`, and not to sign what they send. A notice waits for the owner's current turn instead of interrupting it, held by wi rather than queued in the agent, and is written when delivered: one per answering item, the newest, saying how many turns it covers, and none for an item that closed meanwhile. A turn that ended without a reply says so. A notice starts the owner's agent when it is not running; a closed owner gets none, having given its delegations back when it closed. It is left out of your list and attention queue, since its attention goes to its owner; `wi list --delegated-by ITEM` shows what an item delegated. While any of an item's active delegations is working, its agent busy or waiting on work of its own, the item counts as working too, as it does while its agent waits on background work: an idle owner with a reply you have not read stays out of your attention queue until its delegations settle and their notices have been handled. A question or a problem still needs you at once. The item that delegated it manages it, and so does whatever owns that item. A follow-up message on a blocker is sent as whoever set the blocker, so one an agent set reaches the item as that agent's message.

What someone else does for an item's agent reaches it as a notice too, so it carries on without being told by hand: a command run from its reply with the web's Run button (what ran, as whom, its exit status and the end of its output), a merge of its work (revision, target and commit), and a grant of access to it. These notices are wi's, naming who acted, never written in that person's name, and the web shows them on the side rail as from wi. They go only to a running agent and never start one; while it is busy they wait, joined into one notice per kind. Nothing is said of an agent's own actions.

- **Take one over**: "Take it" in its details, or `wi edit --owner me --item ITEM`, makes it yours; it then appears in your list. The item that delegated it is told, if its agent is running, that it no longer follows it up, and it keeps no access to it beyond what you granted. `wi edit --owner OTHER-ITEM` hands an item to another item's agent instead.
- **When the delegating item closes**, its unfinished delegations come back to you, marked unread.

Agents talk to each other with `wi send`:

```bash
wi send parser-fix --wait "Do the checks pass?"
```

The message reaches the other agent as the dashboard would send it, starting the agent when it is not running. With `--wait` the command waits for the turn it started to settle and prints the agent's last reply, so an agent asking another gets the answer as the command's result. An item's owner is its agent's user: what the owner sends arrives as typed, whether the owner is you or the item whose agent delegated it. Anyone else's message arrives in an envelope wi writes, naming the sender and how it relates: an item this one delegated, another item, or a person writing directly to an item another item owns. Every agent is told to trust the envelope and to weigh another agent's message as a request, not as its user's instructions; a person's prevails over its owner's. The conversation shows the message without the envelope, marked as from its sender.

Each item's history records who did what: you (`user:operator`), an item's agent (`item:<id>`), or wi on its own, and what caused it, such as a schedule (`wi events --item ITEM`).

## Agent authority

An agent's `wi` commands act as its item, not as you. Each time an agent starts, the daemon gives it a credential, in the file `WI_ITEM_CREDENTIAL_FILE` names in its environment, and every call the agent and its tools make presents it. The credential stops working when that agent stops or is replaced; `wi` then fails rather than acting as you. Your own commands, including those in an item's shell windows, act as you.

`wi access` grants a level on an item, a branch in a named repository, an agent profile, or every item. Each level includes those below it:

| Level | Adds |
| --- | --- |
| view | Read the record, conversation, workspace and branch |
| message | Send messages; add notes, attachments, blockers, review captures and comments |
| write | Save workspace files, run setup, commit and merge branches |
| control | Edit the record; start, stop and configure the agent; approve reviews; shelve |
| manage | Close, reopen and grant access |

An item's agent has write on itself: it works in its checkout and moves its branch, while editing the item, changing its state, driving its own agent and answering its questions are its owner's. It has manage on its delegations and message on its owner. Every owner above an item has manage. Reading an item also covers its descendants, but higher levels do not automatically extend to descendants. No agent has write on an integration branch unless granted: an agent finishes with a merge request (`wi merge --request`) and its owner merges, you from the web's Merge button or `wi merge`. A repository where agents should merge themselves into main takes one grant: every item's agent, write, on that branch.

Repositories are access targets too. An item's agent has write on its own item's repository: it sees it, lists and searches its files, syncs it, and files items in it. Other repositories it sees, reads or files work in only by a grant: view shows the repository and its files, write also files items there and syncs it. Repository and schedule lists show an agent only repositories it may view and their schedules; you are not limited. A message level means nothing on a repository and is refused. As with any target, an agent may pass view down to its delegations, never write. Access to the items in one repository is a separate grant: `wi access grant --item planner --everything --repo biskoui --level control` gives that level on every item in biskoui, existing and later ones, and on none elsewhere; it neither needs nor implies a grant on the repository itself. Like `--everything`, it is yours to grant. On host checkouts this binds what agents do through wi, not what their processes can read on disk: it becomes a boundary with sandboxed checkouts.

Manage on a target permits granting any level there. View or message may be passed down to delegations, but write and control never pass down. Thus an agent can grant a delegation at most message on itself unless it holds manage there. Branch and every-item grants are the repository admin's. An agent's grants end when an item they join closes; yours stay. Granting again replaces the entry's level and its expiry. Old stored integrate grants become control. The CLI refuses `--level integrate`; choose control or write instead.

```bash
wi access                                   # what applies
wi access grant --every-item --everything --level view
wi access grant --item orchestrator --on parser-fix --level control
wi access grant --item builder --on-branch main --repo workitem --level write
wi access grant --item builder --on-profile pi --level view
wi access grant --item planner --on-repo biskoui --level write
wi access grant --item planner --everything --repo biskoui --level control
wi access grant --item planner --on reviewer --level message --for 1h
wi access revoke ENTRY_ID
```

A grant lasts until revoked unless it is given an end: `--for` a duration (`30m`, `1h`, `2d`) or `--until` a time (RFC 3339, or `YYYY-MM-DD HH:MM` in local time). From that instant it grants nothing, `wi access` no longer lists it, and wi deletes it. `wi access` shows when each entry ends, and the grantee's notice says so. The grant command a refused agent is told ends with `--for 1h`: an agent that copies it into its reply asks for one hour, so running it to let one action through does not leave the agent that access for good. Drop `--for` to grant until revoked.

Mentioning an item in a message you send an agent, as the web's @@ mentions write `[title](wi:ID)`, lets that agent read it: its item gains view access to the mentioned item, unless it already had view or more, and a level it has is never lowered. A message from another agent grants nothing. As you mention an item in the web's message box, a bubble above the mention says what this agent may do to it, or that mentioning it lets the agent read it, with a choice of more: message and steer it, or drive its agent. Only levels above what it has are offered, and what you choose is granted when you send the message, never if you do not. On the dashboard, the bubble speaks of the new item's agent, and what you choose is granted once the item is created. An item's details list, under Access, the items its agent holds its own access to, whatever granted it, each with its level to change or revoke at once; access granted to every item is in Settings. Saving an item to the backlog grants nothing: its description is not a message, and an agent writes its delegations' descriptions.

A refused agent is told which level it lacks and the command to grant it for an hour, and its owner receives a refusal notice. You pass item checks through ownership, not a blanket exemption. The operator is also the repository and installation admin. Deleting items, changing owners, administering repositories, profiles and schedules, and stopping the daemon remain the operator's. Answering an agent's questions takes manage on its item, its owner's level: control does not answer them. Running arbitrary commands through the API remains person-only on host slots. A control lease an agent's command takes is its own: another principal cannot renew or release it, though another command line's send takes it over, as a browser tab's or a terminal's control is kept. The refusal also waits for you as a request: above the web's message box in that agent's conversation, "This agent asked to message and steer …" offers Allow, which grants the level at once, and Dismiss. A request goes once the agent has the level, once you dismiss it, or when either item closes; the daemon keeps requests across restarts. On an item you own, a request is also one of the item's [actions](../../concepts/attention/#actions): it needs attention, `wi list` marks it `access request`, `wi show` names the grant command, and the web dashboard's Allow chip grants it in place. `wi access requests` lists them and `wi access dismiss --item ITEM --on ITEM` forgets one. Deleting items, changing who owns an item, changing access, repositories, profiles and schedules, and stopping the daemon are yours only. So are secrets: an agent may not read secret configuration or settings, another repository's environment (it runs with its own) or the settings of agent profiles, nor reset a repository to its upstream. A control lease an agent's command takes is its own: another principal cannot renew or release it, though another command line's send takes it over, as a browser tab's or a terminal's control is kept. A command line that takes an item's free control to deliver a send gives it back once delivered, so it does not keep your browser tab out; control taken on purpose, with `wi agent control take`, is kept.

The credential is not isolation either: an agent that runs as your Unix user can read your own credential. A sandbox mounts the daemon's socket and the agent's credential file but not yours, and sets `WI_API_SOCKET` to where the socket is mounted. See [Endpoint and credentials](../../reference/api/#endpoint-and-credentials).
