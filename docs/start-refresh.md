# Refresh a backlog item's start

`wi start --refresh ITEM` opts into starting from the current head of the item's
resolved upstream. Without `--refresh`, starting keeps the recorded base.
The API equivalent is `StartOptions.refresh` on `LifecycleService.StartItem`.

Refresh accepts an absent item branch or one still exactly at its immutable
`created_from_commit`. It fast-forwards only if that commit is an ancestor of
the upstream head. A branch with its own commits is refused with its commit
count and a suggestion to rebase. An unrelated upstream is refused because
refreshing would discard the item's original basis. Use `wi edit --upstream`
if the item should follow a different history.

For the integration branch, refresh first synchronizes its configured remote
as merge does. If synchronization is unavailable or fails, the job reports the
reason and uses the local integration branch. Pending reconciliation must be
finished or aborted first. An upstream item's branch or another local branch
uses its local head; an upstream item without a branch uses its created-from
commit. The job reports which source it used. Dirty checkouts and active Git
operations are refused without discarding changes.

The original `created_from_commit` never changes. The append-only
`work_item.start_refreshed` event records `created_from_commit`,
`started_from_commit`, the upstream ref and the commit distance. Read it with
`wi events ITEM`, or `ItemService.ListItemEvents`. Reviews continue to compare
against the merge base with the upstream, including the first captured revision.

When the start advances, the agent receives a startup message naming both
commits and their distance, even when an ordinary start would send no message.
It warns that the description may describe older code. If agent startup fails,
the refreshed branch and its provenance remain durable.
