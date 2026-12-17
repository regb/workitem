---
title: Review agent work
description: Read an item's revisions, comment, give a verdict, and get corrections.
---

An idle agent is waiting for input, not necessarily finished or correct. Review belongs to the item: Wi keeps what the agent produced as **revisions**, your comments as **threads**, and your conclusion as a **verdict** on one revision. The agent that wrote the code receives the review in its own conversation, and the merge records which revision went in.

## Revisions

A review revision (`r1`, `r2`, …) freezes the checkout as it was: a snapshot commit whose parent is the HEAD the checkout was on, and whose tree is the working tree, uncommitted files included, less the files it lists as excluded with why (an item's attachments, an oversized or unsupported file, files past the snapshot's size limit). It lives under a private ref and never moves the branch, the index or the stash. Diffing the snapshot against its parent shows what was uncommitted when it was taken. Comments, verdicts and merges name a revision, so they always refer to the code as it was then.

Revisions are captured:

- after every turn the agent's driver reports settled, while the item is active with a checkout (`settled`); a capture that fails is recorded as a gap, listed with the revisions (`wi review revisions --json`, and in the web's Change header);
- on demand, with `wi review checkpoint` or Capture in the web (`manual`), to review the checkout as it is now or mark a point to compare against later;
- with an agent's replies to review threads, `wi review reply --capture` (`reply`), so its claim to have addressed a thread points at the code it changed;
- by `wi merge --request` (`manual`), whose request names the revision it captured;
- by every merge (`merge`), which compares it with the revision being merged.

A capture takes a new revision only when the content differs from the latest revision's. Content means the snapshot's files and its exclusions, whatever HEAD the checkout is on, so committing what was uncommitted changes nothing. A settled turn that changed nothing records no revision; a checkpoint, request, reply or merge with no change names the latest revision instead, and `wi review checkpoint` says it was unchanged (`unchanged` in its JSON). When several consecutive revisions hold the same content, the latest one with a verdict is named, so a review is not lost to a copy. `reused` in a capture's result means a retry of the same capture.

So after a review approves `rN`, `wi merge --approved` or `wi merge --request` with nothing changed lands or requests `rN` itself; see [Require review approval](../merging/#require-review-approval).

```bash
wi review --item add-api-retries             # revisions and review state
wi review diff --item add-api-retries        # the latest revision against its base
wi review diff r2 r3 --stat                  # what changed between two revisions
```

A revision's base is the merge base of the item's work and its [upstream](../merging/#choose-the-upstream), so the diff is the item's contribution. Revisions are kept with the item: they need no checkout and stay readable after the item closes. The browser client (`wi web`) shows the same revisions and threads in the item's Code panel.

To run the code, use the checkout `wi workspace status` reports, with the project's own checks. Review the actual diff and output, not just the agent's claim that tests passed.

## Comment and give a verdict

```bash
wi review comment --revision r3 --path client/retry.go --line 42 \
  -m "The final timeout is never reached when the first attempt fails."
wi review drafts
wi review publish --revision r3 --drafts d1,d2 --verdict request-changes \
  --summary "Retry bounds are wrong; see threads."
```

Comments are saved as drafts. Publishing sends a chosen set of drafts and a verdict as one **round**; each comment opens or continues a thread (`t1`, ...). Without comments, record a verdict alone:

```bash
wi review approve r4 -m "Checked the timeout cases."
wi review request-changes r4 -m "Still fails on Windows paths."
```

A verdict is `approve`, `request-changes` or `withdraw-approval`, and applies to one revision: a later revision with different content carries none until someone reviews it, except [across a rebase](#verdicts-across-a-rebase).

Anyone with message [access](../../concepts/access/#access-levels) on the item can review it: you, or another item's agent you gave that access. An item's own agent cannot give a verdict or publish a round on its work.

## Where review stands

Each reviewer's latest verdict on a revision is their standing verdict: an approve or a request for changes, a withdrawn approval leaving none. A revision is approved when a standing verdict approves it and none asks for changes. `wi review verdict rN` lists a revision's verdicts and requests, each with who recorded it; `--json` gives each one's `actor`.

The item shows the latest revision that has standing verdicts, and who gave them:

- `wi show` prints a `Review:` line, such as `approved by review-auth on r4`, with `the item changed since` once a later revision differs from it;
- `wi list` marks the row `approved`, `changes requested` or `review outdated`;
- the web shows the same as a badge on list rows and beside the item's title, naming the reviewers; the title's badge opens the reviewed revision, whose review section lists each reviewer's verdict, message and time.

In the API it is `ItemObservation.review`, on active items.

### Verdicts across a rebase

Like Gerrit's votes across a trivial rebase, verdicts carry to a revision that holds the same change rebased onto a newer base. When a new revision's base (the merge base of its HEAD with the upstream) differs from the latest revision's, wi replays the latest revision's change onto the new base with a three-way merge; when that is clean and gives exactly the new revision's files, the reviewers' standing verdicts are copied onto it, each naming the revision it was given on (`carried_from_revision_id`, and `(given on r3, carried across a rebase)` in listings). Requests for changes carry as approvals do. Any other difference, a resolved conflict included, is new content to review again.

## Verdicts reach the author

Recording a verdict sends a Wi notice to the author's agent, and to its owner when the owner is an item. The notice names the reviewer, item and revision, and includes the summary; thread bodies stay in the review records. It reports a fact, not instructions in the reviewer's name.

- A changes request tells the receiver to read and address the threads, reply with evidence, and request the merge again. It starts a stopped author's agent in headless mode, but never a stopped owner.
- Approval and withdrawal notices go only to running agents.
- A busy agent receives its verdict notices joined, after its turn ends. Retrying the same review operation does not notify twice, and a receiver hears nothing of verdicts its own agent caused.

`wi review notify qN` sends a reminder of a published round to a running agent; it never starts one.

The author's agent answers in the threads:

```bash
wi review threads --unresolved
wi review reply --revision r4 --thread t1 --addressed -m "Fixed in r4; added a test for the final timeout."
```

A reply marked addressed is evidence, not resolution. Only the reviewer resolves, reopens or withdraws a thread, with `wi review resolve|reopen|withdraw tN`.

## Ask for something else

Not every correction needs a review round. Send the agent a message:

```bash
wi send --item add-api-retries \
  "Fix the retry test's final-timeout case, rerun it, and report the result."
```

Use `--file review.md` for longer feedback. Add `--follow-up` to wait for a busy run to settle; otherwise input uses steering semantics. Keep corrections within this task and file independent improvements as separate items. Use `wi wait` for an external dependency, or `shelve` to return work to backlog; see [Lifecycle](../../concepts/lifecycle/).

## Have an agent review

A reviewer can be another item. Create it beside the author, give it message access to the author's item, and require its approval at merge:

```bash
wi new --title "Review API retries" --start --prompt "Review add-api-retries and give a verdict."
wi access grant --item review-api-retries --on add-api-retries --level message
wi merge --item add-api-retries --approved --by review-api-retries
```

The author cannot satisfy approval with a reviewer it delegated itself. See [Require review approval](../merging/#require-review-approval).

## Finish

```bash
wi merge --item add-api-retries
wi close add-api-retries
```

Merge integrates into the item's upstream, the integration branch by default, and commits any uncommitted work first; it does not push or close. Verdicts and unresolved threads never block an ordinary merge or a close: they block only a merge you asked to be `--approved`. Closing keeps the description, conversation and review. A completed item is history, not a place to send new tasks.
