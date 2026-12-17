---
title: Philosophy
description: The design choices behind wi.
---

## The item is the unit, not the session

Agent tools usually organize work around a session: a chat, with a checkout attached. The session is where the work happens, but it is a poor record of it. It has no objective to check the result against, no state, no review, and it ends when its process does.

Wi organizes work around the task. An item states what should be done, owns the branch where it is done, keeps the conversation that does it, and records the review and merge that accept it. The agent process and its terminal are replaceable resources of the item.

## Small tasks, durable records

Each item should have one bounded objective and a clear completion condition. Review the result and close the item; file a different objective as a new item. Closing keeps the description, branch, conversation, review and history without keeping the task active.

## Capture is separate from execution

Filing backlog work does not start an agent or allocate a checkout. Starting is explicit. If creation succeeds but startup fails, the captured task remains.

## Intent and observations stay separate

Lifecycle records what you decided. Agent status records activity. Worktree status records Git condition. An idle agent is not proof that a task is correct or complete; a review verdict is a statement someone made about a specific revision.

## Agents are principals

An agent acts as its item, never as you. What it may do to other items, branches and repositories is a grant you can read and revoke, and every recorded action names who did it and for whom. Delegation follows ownership: an item answers to the item or person that owns it.

## Local control

Wi has no hosted control service. One local daemon owns the work and runs every operation; the command line, the browser client and other tools go through the same API, so none of them holds state of its own. Data stays local unless the chosen agent or Git workflow sends it elsewhere. Wi never pushes.
