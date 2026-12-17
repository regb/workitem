---
title: Merge completed work
description: Merge an item into its upstream branch or item.
---

`wi merge` integrates an active item's work into its upstream. The daemon runs it as a job, so it continues if the command is interrupted.

```bash
wi merge --item auth
```

Wi captures a review revision, commits any uncommitted checkout work to the item's branch as `wi: uncommitted changes at merge`, and checks that the branch then holds exactly the captured content. It then builds the result in the repository store, never in a checkout: it applies the item's whole change, from its merge base to the revision, onto the target's current tip as one squash commit whose parent is that tip, much like `git merge --squash`. With `--rebase` it replays the item's commits onto the tip one by one instead, keeping their messages; that needs linear history, without merge commits. The target and the item's branch both move to the result, and the item's checkout advances to it for continued work. Already-contained work succeeds without an empty commit. The same applies whatever the target: the integration branch, another item's branch, or one named with `--target`.

The squash commit's message is `--message TEXT`, used as given: its first line is the subject and, after a blank line, the rest is the body. Without it, merging the item's merge request uses the message the request carries (`wi merge --request --message TEXT`), so an agent can write the subject and description it asks to land; otherwise the message is the item's title alone. A long message can come from a file, or from standard input with `--message-file -`; a request takes one the same way:

```bash
wi merge --item auth --message-file MERGE_MESSAGE.md
wi merge --request --message-file MERGE_MESSAGE.md
```

With `--rebase` there is no squash message: commit leftover work yourself first, with `wi workspace commit --message TEXT`, for it to land as a commit of its own instead of `wi: uncommitted changes at merge`.

A running agent turn or capture must finish before merging. The item's own agent may merge from inside its turn. An idle agent may stay online.

Merging requires write on the resolved target, and on the source item one of: being its own agent, its outstanding merge request for that revision and target, or write on it. A branch belonging to an item is checked as that item, even when named through `--target`. No agent has write on an integration branch unless granted, so an item's agent requests the merge (`wi merge --request`) and its owner merges it: an owner agent with `wi merge`, you with the Merge button on the item's page or `wi merge --item`. Merging into another item's branch needs write on that item. See [Ownership and access](../../concepts/access/#access-levels) for the access ladder and grant commands.

## Request a merge

```bash
wi merge --request --message "Add bounded retries to the API client"
wi merge --withdraw
```

An agent that may not write to its target finishes by requesting the merge. The request names a revision of the current work and records the target, the proposed message and the mode. The owner then merges that request: an owning agent is told once the requesting turn settles, and an item you own is listed as ready to merge. A plain `wi merge` uses the outstanding request's revision, target, message and mode.

A request stops counting when it is **outdated**, because the checkout changed since its revision, or **conflicting**, because its revision no longer integrates into the target. Wi tests outstanding requests again whenever their target moves, and tells the item's agent of a conflict. Request again after updating the work.

## Choose the upstream

An item's upstream is where it starts and where it merges back. Same-repository delegations default to the calling agent's item. Person-created items and cross-repository delegations default to the integration branch. Pass `--no-upstream` at creation to choose integration explicitly, or set `--upstream` to a branch in the owned repository store or another item in the same repository:

```bash
wi new --title "Parser changes" --upstream orchestrator
wi new --title "Release fix" --upstream develop
wi edit --item parser-changes --upstream orchestrator
wi edit --item parser-changes --no-upstream
```

Item selectors take precedence over branch names. Use `branch:NAME` to select a branch whose name also selects an item, or `item:SELECTOR` to require an item.

Without `--base`, creation starts at the upstream branch's head. If an upstream item has not had a checkout yet, its branch does not exist, so creation uses that item's immutable starting commit instead. This lets you plan a parent and children together in the backlog. The item upstream stays recorded. An explicit `--base` wins. Changing the upstream later does not change the immutable starting commit or rebase the item. The current review base is the merge-base of the item branch and upstream.

Without a recorded upstream, Wi uses the repository's integration branch. Taking over an item or changing its owner never changes its upstream. Item upstreams cannot form cycles. A closed upstream item cannot receive a default merge; set another upstream with `wi edit --upstream`. If the upstream item has no branch yet, start it with `wi start ITEM` before merging into it. Until that branch exists, `wi show` leaves ahead/behind counts unavailable.

Override the target for one merge without changing the record:

```bash
wi merge --item auth --target develop
```

`wi show` labels the recorded merge destination and shows ahead/behind against it. When the destination is the integration branch, counts still use its remote tracking ref when configured, as of the last fetch.

## Require review approval

```bash
wi merge --item auth --approved
wi merge --item auth --approved --by reviewer
```

Verdicts never block an ordinary merge: approval is required only when the merger asks for it. Approval applies to a captured revision: the item's outstanding request's, `--revision rN`, or else the merge's own capture. Since a capture with unchanged content names the latest revision rather than taking a new one, `wi merge --approved` right after a review approved `rN` checks and lands `rN`; any change since makes a new revision that lacks the approval. With `--revision rN`, the merge captures the checkout again and refuses unless its content is identical to rN's, then lands rN: approve the revision you reviewed and merge that one, whichever revision the merge request names. Verdicts carry to another revision only when it holds the same change rebased onto a newer base, as Gerrit copies votes across a trivial rebase; see [Verdicts across a rebase](../review-and-follow-up/#verdicts-across-a-rebase). Any other change needs approving again. The latest verdict from each reviewer counts. Requirements are checked under the same operation lock that records verdicts, through target publication.

Without `--by`, the author's own agent, its delegations, and reviewers controlled by its item-owner chain below the merger neither satisfy approval nor block with requests for changes. An independent item with message access, or a person, can approve. Labels do not establish independence.

With `--by`, you choose the required reviewers explicitly, so an orchestrator can name a sibling reviewer it delegated. Naming the source itself or any of its transitive delegations is refused. Other reviewers' requests for changes still block unless they belong to the source's own delegation tree.

## Remote synchronization and target checkouts

When merging into the repository's integration branch, Wi synchronizes its configured remote upstream first. `--local` skips that synchronization. Merges into another branch, including another item's branch, do not synchronize the integration branch. Wi never pushes.

The target branch must exist in the owned store. Wi refuses to advance the integration branch while it is checked out there. An original onboarding checkout is independent and is not synchronized. If a target is checked out in an external worktree, Wi refuses to modify it. A non-integration target checked out in a Wi-owned slot is synchronized when safe; dirty paths must not overlap incoming changes.

## Failures and partial outcomes

A merge that would conflict is refused before anything changes: no ref or checkout moves, and the error names the conflicting files and the target's commits since the item's merge base. The item's branch is then rebased in its checkout, usually by its agent, and the merge or request tried again. In a host worktree, `git rebase` onto the target branch (after `wi repo sync` for the integration branch); in a sandbox, container or VM slot, which has no remote, `git rebase origin/upstream`, which wi refreshes on the refusal; the next capture, commit or request exports the rebased branch. Wi has no command that rebases, and branches are not moved around it with Git. Target publication uses compare-and-swap, so a concurrent target change cannot be overwritten.

If the merged change differs from the one that was reviewed, because the target moved in between, the merge succeeds with a warning. Unresolved threads and unpublished drafts also warn without blocking.

Successful durable steps remain if a later step fails, including remote synchronization, source commits, or target publication. Inspect the reported partial outcome before retrying. `--json` returns the finished job with its integration result, warnings, or error. Review merge records retain the actual target ref, including a one-time explicit override.

## Finish the item separately

Merge does not close the item or release its workspace. Verify the integration, push with Git if needed, then close it:

```bash
wi close auth --resolution completed
```

The task record remains available after closing.
