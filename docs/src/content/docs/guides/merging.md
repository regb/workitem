---
title: Merge completed work
description: Merge an item into its upstream branch or item.
---

`wi merge` integrates an active item's work into its upstream. The daemon runs it as a job, so it continues if the command is interrupted.

```bash
wi merge --item auth
```

Wi captures a review revision, commits uncommitted checkout work, rebases onto the target, and creates one squash commit. Its message defaults to the item title. Use `--message TEXT` to change it, or `--rebase` to preserve the rebased commit series instead of squashing. The item's branch and checkout advance to the result for continued work. Already-contained work succeeds without an empty commit.

A running agent turn or capture must finish before merging. The item's own agent may merge from inside its turn. An idle agent may stay online.

Merging requires write on the resolved target, and on the source item one of: being its own agent, its outstanding merge request for that revision and target, or write on it. A branch belonging to an item is checked as that item, even when named through `--target`. No agent has write on an integration branch unless granted, so an item's agent requests the merge (`wi merge --request`) and its owner merges it: an owner agent with `wi merge`, you with the Merge button on the item's page or `wi merge --item`. Merging into another item's branch needs write on that item. See [Agent authority](../delegation/#agent-authority) for the access ladder and grant commands.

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

Approval applies to a captured revision. Merge the item's outstanding request or pass `--revision rN`. The latest verdict from each reviewer counts. Requirements are checked under the same operation lock that records verdicts, through target publication.

Without `--by`, the author's own agent, its delegations, and reviewers controlled by its item-owner chain below the merger neither satisfy approval nor block with requests for changes. An independent item with message access, or a person, can approve. Labels do not establish independence.

With `--by`, you choose the required reviewers explicitly, so an orchestrator can name a sibling reviewer it delegated. Naming the source itself or any of its transitive delegations is refused. Other reviewers' requests for changes still block unless they belong to the source's own delegation tree.

## Remote synchronization and target checkouts

When merging into the repository's integration branch, Wi synchronizes its configured remote upstream first. `--local` skips that synchronization. Merges into another branch, including another item's branch, do not synchronize the integration branch. Wi never pushes.

The target branch must exist in the owned store. Wi refuses to advance the integration branch while it is checked out there. An original onboarding checkout is independent and is not synchronized. If a target is checked out in an external worktree, Wi refuses to modify it. A non-integration target checked out in a Wi-owned slot is synchronized when safe; dirty paths must not overlap incoming changes.

## Failures and partial outcomes

Rebase conflicts leave the target unchanged and stay in the source checkout for `git rebase --continue` or `git rebase --abort`. Target publication uses compare-and-swap, so a concurrent target change cannot be overwritten.

Successful durable steps remain if a later step fails, including remote synchronization, source commits, or target publication. Inspect the reported partial outcome before retrying. `--json` returns the finished job with its integration result, warnings, or error. Review merge records retain the actual target ref, including a one-time explicit override.

## Finish the item separately

Merge does not close the item or release its workspace. Verify the integration, push with Git if needed, then close it:

```bash
wi close auth --resolution completed
```

The task record remains available after closing.
