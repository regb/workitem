---
title: Ownership and access
description: Who owns an item, how items report to their owners, and what agents may do.
---

Two rules let items work together without an agent ever standing in for you:

- **Every item has an owner**: you, or the item whose agent created it. The owner is the agent's user.
- **Every agent acts as its item.** What it may do to anything else is an access level, held by default or granted.

## Ownership

An item you create is yours. An item an agent creates with `wi new`, whether you asked it to file something for later or it split off part of its work, is a **delegation**: it is owned by the agent's item, and that agent follows it up. Ownership forms a tree, with a person at the top.

- A delegation stays out of your list and attention queue, since its attention goes to its owner. `wi list --delegated-by ITEM` shows what an item delegated; the item's page shows its open delegations above the composer and all of them in its details.
- While any of an item's active delegations is working, the item counts as working too. An idle owner with a reply you have not read stays out of your attention queue until its delegations settle and their notices have been handled. A question or a problem still needs you at once.
- **Take one over** with "Take it" in its details, or `wi edit --owner me --item ITEM`. It then appears in your list. The item that delegated it is told, if its agent is running, and keeps no access to it beyond what you grant. `wi edit --owner OTHER-ITEM` hands an item to another item's agent instead.
- **When the delegating item closes**, its unfinished delegations come back to you, marked unread.

Ownership and [upstream](../../guides/merging/#choose-the-upstream) are separate: the owner is who an item answers to, the upstream is where its branch merges. Changing one never changes the other.

## Notices travel up

When a delegation's turn ends, or it waits on a question, the owning item's agent receives a **notice** from it, quoting its reply or naming the question. The owner can then answer it, or merge and close it: agents close the items they delegated once their work is merged or no longer needed, without asking.

- Notices travel up the ownership tree only. A turn that answered a notice is reported to that item's own owner, so agents never notify each other back and forth.
- A notice waits for the owner's current turn instead of interrupting it. Wi holds it and writes it when delivered: one per answering item, the newest, saying how many turns it covers, and none for an item that closed meanwhile. A turn that ended without a reply says so.
- A notice starts the owner's agent when it is not running. A closed owner gets none.
- No notice is sent for a turn the owner already waits on with `wi send --wait`.

What someone else does for an item reaches its agent as a notice too, so it carries on without being told by hand: a command run from its reply with the web's Run button (what ran, as whom, its exit status and the end of its output), a merge of its work (revision, target and commit), a [review verdict](../../guides/review-and-follow-up/#verdicts-reach-the-author), and a grant of access to it. These notices are Wi's, naming who acted, never written in that person's name. Run, merge and grant notices go only to a running agent and never start one; while it is busy they wait, joined into one notice per kind. Nothing is said of an agent's own actions.

## Messages between items

```bash
wi send parser-fix --wait "Do the checks pass?"
```

The message reaches the other agent as the dashboard would send it, starting the agent when it is not running. With `--wait` the command waits for the turn it started to settle and prints the agent's last reply, so an agent asking another gets the answer as the command's result.

What an item's owner sends arrives as typed, whether the owner is you or the delegating item's agent. Anyone else's message arrives in an envelope Wi writes, naming the sender and how it relates: an item this one delegated, another item, or a person writing directly to an item another item owns. Every agent is told to trust the envelope and to weigh another agent's message as a request, not as its user's instructions; a person's prevails over its owner's.

A follow-up message on a [blocker](../lifecycle/#follow-up-messages) is sent as whoever set the blocker.

## Agents act as their item

Each time an agent starts, the daemon gives it a credential, in the file `WI_ITEM_CREDENTIAL_FILE` names in its environment, and every call the agent and its tools make presents it. The credential stops working when that agent stops or is replaced; `wi` then fails rather than acting as you. Your own commands, including those in an item's shell windows, act as you.

Each item's history records who did what: you (`user:operator`), an item's agent (`item:<id>`), or Wi on its own, and what caused it, such as a schedule. Read it with `wi events --item ITEM`.

## Access levels

Each level includes those below it:

| Level | Adds |
| --- | --- |
| view | Read the record, conversation, workspace and branch |
| message | Send messages; add notes, attachments and blockers; capture revisions, comment and give review verdicts |
| write | Save workspace files, run setup, commit and merge branches |
| control | Edit the record; start, stop and configure the agent; shelve; move to a placement profile it may also use |
| manage | Close, reopen and grant access |

A level is held on a target: an item, a repository, a branch or a named environment of a repository, an agent profile, a placement profile, or every item (optionally within one repository).

### What is held without a grant

| Who | On | Level |
| --- | --- | --- |
| The owner of an item, and every owner above it | The item | manage |
| An item's agent | Its own item | write |
| An item's agent | The items it delegated | manage |
| An item's agent | The item that owns it | message |
| An item's agent | Its item's repository | write |

- **Write on itself** means an agent works in its checkout and moves its branch. Editing the item, changing its state, driving its own agent and answering its questions are its owner's.
- **No agent has write on an integration branch.** An agent finishes with a merge request (`wi merge --request`) and its owner merges: you from the web's Merge button or `wi merge`, or an owning agent into its own branch. A repository where agents should merge themselves into main takes one grant: every item's agent, write, on that branch.
- **Write on its repository** means it sees it, lists and searches its files, syncs it, and files items in it. Other repositories it sees, reads or files work in only by a grant: view shows the repository and its files, write also files items there and syncs it. Repository and schedule lists show an agent only what it may view.
- A repository's named [environments](../workspaces/#named-environments) are targets too: write on one lets an agent give it to the items it creates (`wi new --env`), and work in or drive another item that holds it; view lets it read its variables. An agent reads the environment its own item holds without a grant.
- Reading an item also covers its descendants; higher levels do not extend to descendants.
- You pass item checks through ownership, not a blanket exemption. The operator is also the repository and installation admin.

### Grants

```bash
wi access                                   # what applies
wi access grant --item orchestrator --on parser-fix --level control
wi access grant --item builder --on-branch main --repo workitem --level write
wi access grant --item builder --on-profile pi --level view
wi access grant --item planner --on-repo biskoui --level write
wi access grant --item deployer --on-env deploy --repo biskoui --level write
wi access grant --item planner --everything --repo biskoui --level control
wi access grant --item planner --on reviewer --level message --for 1h
wi access grant --every-item --everything --level view
wi access revoke ENTRY_ID
```

- Manage on a target permits granting any level there.
- An agent may pass view or message down to its delegations, never write or control. So it can grant a delegation at most message on itself unless it holds manage there.
- Branch and every-item grants are the repository admin's. `--everything --repo NAME` gives a level on every item in that repository, existing and later ones, and on none elsewhere; it neither needs nor implies a grant on the repository itself.
- A message level means nothing on a repository and is refused.
- An agent's grants end when an item they join closes; yours stay. Granting again replaces the entry's level and its expiry.
- A grant lasts until revoked unless it is given an end: `--for` a duration (`30m`, `1h`, `2d`) or `--until` a time (RFC 3339, or `YYYY-MM-DD HH:MM` in local time). From then it grants nothing and Wi deletes it. `wi access` shows when each entry ends.

Mentioning an item in a message you send an agent, as the web's @@ mentions write `[title](wi:ID)`, lets that agent read it: its item gains view on the mentioned item unless it already had view or more. A message from another agent grants nothing. Above the web's message box, each item the draft mentions shows what this agent may do to it, with a choice to let it message and steer that item, or drive its agent.

### Refusals and what stays yours

A refused agent is told which level it lacks and the command that grants it for an hour (`--for 1h`), so letting one action through does not leave that access for good; drop `--for` to grant until revoked. Its owner receives a refusal notice.

The refusal also waits for you as an **access request** until the agent has the level, you dismiss it, or either item closes. On an item you own it is one of the item's [actions](../attention/#actions): the item needs attention, `wi list` marks it `access request`, and `wi show` names the grant command. `wi access requests` lists them and `wi access dismiss --item ITEM --on ITEM` forgets one.

Some things are a person's whatever the grants: deleting items, changing owners, administering repositories, profiles and schedules, stopping the daemon, and running a command as you through the API. Answering an agent's questions takes manage on its item, its owner's level: control does not answer them. A terminal on a host checkout is your own shell; it takes write on the item, which a sandboxed agent cannot hold on a host item. A control lease an agent's command takes is its own: another principal cannot renew or release it, though another command line's send takes it over.

## Access is not isolation

On host checkouts, access binds what agents do through Wi, not what their processes can read on disk: an agent that runs as your Unix user can read your files, your credential included. It becomes a boundary when the agent runs in a [sandboxed placement](../workspaces/#placements), which mounts the daemon's socket and the agent's own credential file but not yours. See [Endpoint and credentials](../../reference/api/#endpoint-and-credentials).
