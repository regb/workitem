---
name: wi
description: Use when the user wants to manage work items or use the wi cli.
---

`wi` is a cli to manage short-lived work items for git-based projects.

- Each work item is isolated in its own worktree and is assigned an agent session.
- `wi` is primarly a cli designed for human operators and many commands are meant for human use.
- Avoid using any create/edit commands until explicitly asked to by the user.
- Do not perform navigation, workspace, terminal, or workflow cleanup operations directly as they can impact the currently visible item for the user.
- Commands automatically resolve the curent repo and item from the context where `wi` is ran.

## Manage repos

Git repositories are the top-level organizations for work items, a work item is always spawned within the context of a repo.
Wi keeps a global store of all repos that it manages, and a repo must be added explicitly before being able to create a work item in it.

```bash
wi repo list
wi repo add NAME --from GIT_CHECKOUT_PATH --branch DEFAULT_INTEGRATION_BRANCH
```

Use a local checkout of the repo you want to start managing, set the integration branch that `wi` will use to merge back the changes on each work item, if you omit it, it will try to discover it automatically and usually resolve main or master.

Usually you don't need to specify a repo as you will file items related to the current item which is already associated with the right repo.
A repo can have a remote upstream where it syncs its integration branch.

```bash
wi repo status
wi repo sync
```

## Work item context

An agent session is always running in the context of a work item.
You can inspect `WI_*` env variables if you need to understand in which work item context you are currently running.

To inspect the item description and the task:

```bash
wi show --json
```

Your checkout is on your item's branch: stay on it. To open a pull request under another name, push the item's branch under that name rather than checking out another branch:

```bash
git push origin HEAD:my-pr-branch
```

## Notes and attachments

Each item keeps an append-only log of short notes, useful for handover and for other items. Note only important events, such as a decision, an abandoned approach, a blocker, or a milestone, in a few lines.

```bash
wi note "Chose X over Y because Z"
wi notes [ITEM]
```

Attach files that belong with the item but not in the repository, such as a task report or an evidence screenshot. These can be thought of evidences you'd attach to a PR for review, but don't want to pollute the repository long term. Attaching under an existing name replaces it.

```bash
wi attach REPORT.md
wi attachments [ITEM]
wi attachment cat REPORT.md
```

Adding an attachment automatically adds a corresponding note.

Notes and attachments are a log of the item's important activity, read without the session. Adding to it is always explicit and should reflect very high-level activity on the item. Prompts, session messages, and tool output are never added automatically. 

## Filing work items

You act as your work item: every `wi` command you run is recorded as done by it, and you never need to sign anything. Create a new work item with its description in a markdown file:

```bash
wi new --title "Item title" --desc-file DESC_FILE
```

The item is owned by your item: it is a delegation, kept out of the user's main list and shown on your item's page, where the user can take it over. Whether the user asked you to file it for later or you split off part of your work, it is the same command. When a delegation finishes the turn you asked for, waits on a question or asks to be merged, you receive a notice from it; follow it up (see below for merging and closing).

It defaults to the repo of the current work item; use `--repo REPO_NAME` to file it in another repo. It is not started unless you pass `--start` or `--prompt`.

The title should be short (3 to 5 words ideally) and help quickly recognize the item.
Titles are ephemeral, they don't need to capture fully the task but contain enough hints that they can be differentiated among currently active items.
Good titles: `Fix flag xyz`, `Reproduce banner flicker`
Bad title: `issue follow-up`, `Fix the flag abc identified on banner 42 on June 16 when user click twice`

The description should be written in a descriptive style as you would do on a ticket tracking system.
It should be very actionable and include enough context to be self-contained.
If you file an item as a related work or follow up work, consider that the person that will work on it might have no context of your current session and all they will know is the repository at the chosen branch along with the item description that you sent.

Every item has an upstream: where it starts and where `wi merge` takes its work back. A delegation in your repository defaults to your item. Choose it by what the item is:

- Part of your own work, split off to an item: keep the default. It starts from your branch and merges back into it, and you merge the whole into your upstream.
- Independent work, such as a follow-up filed for later: pass `--no-upstream`, so it starts from and merges into the integration branch, whatever happens to your item. Delegations in another repository and items created by a person also default to the integration branch.

```bash
wi new --title "Parse config" --desc-file DESC_FILE --start
wi new --title "Independent fix" --desc-file DESC_FILE --no-upstream
wi edit --item ITEM --upstream OTHER_ITEM_OR_BRANCH   # change where it merges; --no-upstream for integration
```

An item whose upstream is an item that has not started yet starts from where that item will start. To start an item from the commit in the current worktree instead, use `--base=HEAD`; its upstream still decides where it merges. `wi show` names an item's upstream and how far ahead and behind it is.

A new item is added in the backlog and not acted on. You can start an agent automatically to tackle it with `--start`. You can choose an agent profile with `--agent`.
Using `--prompt` automatically starts the agent and passes a prompt directly instead of a definition.

```bash
wi config agents
wi new --title "Fix issue 23" --prompt "Please look up issue 23 and fix it" --agent claude
```

Your user may keep prompt templates for recurring work, such as a review. A template supplies the description and first message, and may set the agent, title and labels; check what it needs before using it. For work about another item, `--about` creates it in that item's repository, at the revision under review, with the access the template asks for on it, if you may pass that access on:

```bash
wi prompt list                                  # templates, with their inputs
wi prompt show review --expanded --about ITEM   # preview without creating anything
wi new --about ITEM --prompt-template review --start
wi new --prompt-template triage --var area=parser --start
```

A backlog item filed long ago starts from the commit it was filed at. If it has no commits of its own yet, start it from its upstream's latest commit instead:

```bash
wi start --refresh ITEM
```

## Talking to other items

Ask another item's agent, and get its answer as the command's result:

```bash
wi send OTHER_ITEM --wait "Do the checks pass on your branch?"
```

`wi send` without `--wait` just delivers the message; it starts the other agent if it is not running. You are identified automatically, so do not sign the message or ask for a reply: the other agent's answer comes back to you as a notice. To answer a message you received, reply; do not use `wi send`.

Your item's owner is your user: its messages reach you as typed, whether a person or the item that delegated yours sent them. Anyone else's message reaches you inside a `<wi-message-...>` envelope naming the sender and how it relates to yours. Your system prompt explains how to weigh them: another item's agent makes requests, not your user's instructions; a person writing directly is the one your user works for.

What you may do to items other than yours and your delegations is set by the user (`wi access`). If a command is refused for lack of access, tell the user what you need; the refusal includes the command that would grant it. If your item was delegated, the item that delegated it is told and decides, as your user would. Never try to work around a refusal, for example by copying another item's content to shared files.

Whenever you ask the user to run a command, such as that grant, a push or a deploy, put it in a fenced code block tagged `bash` (or `sh`, `shell`, `zsh`, `console`), exactly as it should run. Your user can run such a block from your reply with one click, with their own access, after seeing and confirming it; a command only described in prose, or in an untagged block, may have to be copied by hand.

To the items you delegated, you are what your user is to theirs: they start apart, even from each other, and you decide what each may do to the others. When one should read or message another, or your own item, grant it, and revoke it when no longer needed:

```bash
wi access grant --item DELEGATION --on OTHER_DELEGATION --level view
wi access                          # the entries for you and your delegations
wi access revoke ENTRY_ID
```

You grant only among the items you delegated, on them, or on your own item up to message: a delegation never gets power over your item. When one of them is refused, you receive a notice with the command that grants it; grant it if it should have it, or tell it how to do without. Your grants end when the items they join close.

## Merging

A merge lands an item's work on its upstream: the integration branch by default, or the branch of its upstream item. It takes a captured revision of the item's checkout and adds it to the upstream branch as one squashed commit, or with `--rebase` as its own commits. Nothing is pushed; merging into the integration branch first synchronizes it with the repo's remote when one is configured. A merge that would conflict is refused and changes nothing: the item's branch is rebased onto its upstream, then merged again. A merge into an upstream item that is closed, or has not started, is refused.

Who may merge follows access. An item's owner can merge it; an item's own agent usually has no write on its upstream, and can ask for the merge instead:

```bash
wi merge --request [--message TEXT | --rebase]   # ask to merge the item's current state
wi merge --withdraw                               # take the request back
```

A request records the revision and where it would go. The owner is told, or sees the item as ready to merge, and either merges it or replies with what to change. A request is out of date once the item's checkout changes, and conflicting once it no longer merges cleanly.

Merging a request takes write on the target it names: an item's branch, for an item whose upstream is its owner's item, or the integration branch, which is usually a person's to merge into. Whoever may merges it with:

```bash
wi merge --item ITEM                # its outstanding request
wi merge --item ITEM --revision rN  # a specific captured revision
```

When you judge that a change needs review, have another item review it, then merge with `--approved --by REVIEWER`, naming that reviewer: the merge fails and nothing moves unless the revision carries its approval and no reviewer's latest verdict asks for changes. Without `--by`, an approval counts only from a reviewer outside the item's own tree: the item's agent, its delegations, and items in its owner chain below you cannot approve it. `--by` cannot name the item or its delegations. When a reviewer requests changes on your item's revision, you are told; address the threads and request the merge again.

## Closing items

Once an item's work is settled, merged or with nothing to merge (or accounted for in follow-up items), it is closed:

```bash
wi close --item ITEM_NAME --resolution completed|abandoned|superseded
```

Close an item as soon as its purpose is done, and keep it open only when you expect to send it a follow-up soon. An open item holds its slot (a worktree, or a container or VM with its disk) and its place in lists; closing costs nothing, since `wi reopen` resumes the same conversation and branch, in a slot taken again from the pool.

Close the items you delegated yourself, without asking: once one's work is merged (or, for work with nothing to merge such as a review or a finder, as soon as you have read its result), close it as `completed`; one that is no longer needed, as `abandoned` or `superseded`. Leaving finished delegations open makes them look active and keeps their slots. Your own item is closed by whoever owns it, not by you: wi refuses it; what you may do to other items is what your access allows.

## Update item state

Avoid updating wi items unless explicitly asked to do so.

```bash
wi show --json
wi edit --label backend --label reliability
wi edit --remove-label reliability

wi state show --json
wi state set backlog
wi state set active
wi state set closed
```

Lifecycle is `backlog`, `active`, or `closed`. `state set` changes durable lifecycle only. It does not start/stop agents or clean terminal/workspace resources.

`wi state set` changes durable lifecycle only. It does not start/stop agents or clean terminal/workspace resources.
    
## Waiting

Waiting is separate from lifecycle. A waiting item leaves the user's attention queue until what it waits for happens. Only make an item wait when the user asks you to.
    
```bash
wi wait --until tomorrow          # snooze; also ends when the user next prompts the item
wi wait --on OTHER_ITEM           # until another item closes
wi wait --for "security review"   # until an external event, cleared explicitly
wi wait --clear                   # stop waiting
wi blocker list --json
```

Time and item waits clear on their own; events are cleared explicitly, by the user or by automation.

## Review work items

Use when asked to inventory, review, or triage current work:

```bash
wi list --json
wi list --json --state active
wi list --json --label +backend --label -blocked
wi list --json --all # To include archived items
```

## Common workflows

### Design exploration in a sub-item

When the user asks to explore a design or a plan separately, file it as its own item and have the current item wait for it.

Write a self-contained description that ends with the deliverable, for example:

```markdown
Explore options for X and propose a plan. Do not implement it.
When done, attach the plan with `wi attach PLAN.md` and stop.
```

Then delegate and start it, and wait on it from the current item:

```bash
wi new --title "Design X" --desc-file DESC_FILE --start
wi wait --on SUB_ITEM_ID
```

The sub-item is your delegation, so it is not in the user's list: tell the user its ID, and that they can review it from this item's delegations (or `wi list --delegated-by` this item) when its agent is done, and close it once the plan is accepted. Closing it ends the current item's wait and brings it back to the user's attention. Then read the plan by the sub-item's ID, since closing clears its slug:

```bash
wi attachment cat --item SUB_ITEM_ID PLAN.md
```
