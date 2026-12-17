---
title: Token usage and cost
description: How wi counts the tokens each item used, what they cost, and what the counts leave out.
---

wi counts the tokens the models used for each item, and what they cost. `wi show` has them on one line:

```text
Usage:  1.2M in, 48M cached, 310k out, ≈ $41.20 (+ 3 delegations ≈ $12.75)
```

`in` is the input not read from a cache, `cached` what was read from one. This is about what was used. How much of a subscription's quota is left is [another question](../../reference/provider-usage/), which `wi usage` and `wi account usage` answer.

```bash
wi usage item auth --tree              # one item, and what it delegated
wi usage stats --by week --since 12w   # everything, by week
wi usage stats --by item --top 10      # the items that used most
wi usage stats --by day,model --repo wi
```

## Where the counts come from

Every harness records the tokens of its model requests in its own conversation files. The daemon already reads these files as they grow, and adds up the counts. No agent is asked anything, and restarting an agent or the daemon neither loses nor repeats a request.

wi keeps only sums, by hour, model, account, harness, profile and placement: no requests, prompts or paths. The counts are:

| Count | Meaning |
| --- | --- |
| Input | Sent to the model, and not read from a cache |
| Cache read | Input read from a cache |
| Cache write | Input written to a cache; where a provider has two lifetimes, the longer is also counted apart |
| Output | Written by the model, reasoning included |

An item's usage includes the subagents of its harness. Usage belongs to the item that ran it: when a conversation is forked into a new item, the copied history stays with the first one. Titles that wi has a model write for an item are counted too, as `invocation` under `--by kind`.

Items that an agent [delegated](../../guides/delegation/) have their own usage, shown next to the owner's. The sum follows ownership as it is now, so an item given to another owner takes its usage along.

## What the counts leave out

Counts can be too low, never silently: when something is known to be missing, `wi show` says `[partial]` and `wi usage item` says why.

| Harness | Counted | Not counted |
| --- | --- | --- |
| Claude | Every request of the conversation and its subagents | Requests that compact the conversation, and small ones Claude Code makes in the background, such as for its own titles: its files do not have their tokens |
| Codex | Every request of the thread and its child threads | Child threads run before wi counted usage |
| Pi | Every request, compactions included | |
| Antigravity | Every prompt, as the sum of its requests | Work `agy` resumes by itself, title requests, and everything before wi counted usage |

In rare cases Claude counts are slightly high: a subagent started by another subagent can begin with a copy of the first one's history, which nothing in the files tells apart.

## Cost and estimate

Amounts are the tokens at the provider's API prices. What they mean depends on who pays:

- An [account](../agents/#accounts) that is an API key pays by the token: the amount is the cost, shown as `$41.20`.
- A subscription does not. The amount is an estimate of what the same use would have cost by the token, shown as `≈ $41.20`. So is that of a harness's own login, which wi cannot tell apart.

wi has a table of list prices for Anthropic, OpenAI and Google models; `wi usage prices` shows it, with the date and pages it comes from. The daemon never fetches prices. Add your own for other models or negotiated rates, in dollars per million tokens:

```bash
wi usage prices set my-gateway/vendor/some-model --input 0.5 --output 2
```

The part before the first `/` is the provider, who bills, as [accounts](../agents/#accounts) name it. Your prices come before the table's. A model that has no price in either is counted at the harness's own figure when it has one, as Pi often does. Otherwise its tokens are reported as `unpriced`, not as free.

A price applies to what is counted from then on. `wi usage rebuild` prices the rest again.

## Count earlier conversations

wi counts from the version that introduced this. Run this once to count the conversations from before:

```bash
wi usage rebuild
```

It reads the conversation files again, as a job, and replaces the totals it finds there, so running it twice changes nothing. Profiles, accounts and placements are known only for recent runs: earlier usage has none.

## Time

Days, weeks and months are those of the daemon's time zone, or of `--time-zone`. Weeks begin on Monday. Usage older than 35 days is kept by the day instead of by the hour, so another time zone no longer moves it.

## How long it is kept

Totals are kept for good. 90 days after an item closes, its own breakdown by day becomes one sum per model; the statistics of the installation keep their days. Deleting an item deletes its usage, and leaves it in those statistics.

## Who sees it

Anyone who may [view](../access/) an item sees its usage, with the total of its delegations. `wi usage item --tree` names only the delegations you may view, and says how many others there are.

`wi usage stats` covers everything for the installation admin, for another person the items they may view, and for an item's agent its own item and its delegations. Only the installation admin sees account names; others see the provider. Setting prices and rebuilding are the installation admin's.
