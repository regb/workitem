---
title: Schedule recurring work
description: Start a new item on a cron schedule, or once at a time.
---

A schedule starts a new item in a repository on a cron schedule, or once at a time you choose. Each firing is an ordinary item, created and started exactly as if you had sent its prompt from the dashboard: its agent starts with the prompt, the prompt becomes the item's description, and its title is generated from the prompt unless the schedule sets one. Schedules live in the daemon, so they fire without any client open.

```bash
wi schedule add --repo workitem --cron "0 9 * * 1-5" --agent claude \
  --prompt-file triage.md --title "CI triage {{date}}"
wi schedule                 # list schedules, their next and last runs
wi schedule run 01M7        # fire now, without changing the next run
wi schedule disable 01M7
wi schedule edit 01M7 --cron "30 8 * * 1-5"
wi schedule rm 01M7
```

A schedule has a repository, a cron expression or a one-off time, an agent profile and a prompt, all required, and optionally a title and labels for the items it creates, and a model and thinking level for their agents (`--model`, `--reasoning`); without them, runs use the profile's. The prompt is stored in the schedule itself, in the daemon. `--prompt-file` and `--stdin` are only ways to pass a long prompt: the command reads the file or standard input once, when `add` or `edit` runs, and sends its text. The file can live anywhere, even a temporary file. wi does not keep its path or read it again, so later changes to the file have no effect. To change the prompt, pass the new text to `wi schedule edit ID` with `--prompt`, `--prompt-file` or `--stdin`. `wi schedule --json` shows the full stored prompt.

In the web app, schedules are under **Settings → Schedules**, where a toggle enables or disables each one. Editing one picks its agent, model and thinking level the way new work does.

## One-off schedules

A one-off runs once, at a time, which makes it a handy reminder: its item reaches you with the prompt's work done, or with the prompt as the task. It is the same kind of schedule, listed, edited, run and removed the same way, with a time instead of a cron expression.

```bash
wi schedule add --repo workitem --in 2h --agent pi --prompt "Remind me to check the deploy"
wi schedule add --repo workitem --at "2026-12-01 09:00" --agent claude --prompt-file review.md
wi schedule edit 01M8 --at 17:30    # a new time; a one-off that already ran runs again
wi schedule edit 01M8 --cron @daily # make it repeat
```

`--in` takes a duration (`30m`, `2h`, `1d`). `--at` takes a date and time, or only a time for the next one to come, read in `--time-zone` or the local time zone, or an RFC 3339 time. A one-off's time must be in the future. Once it ran, it turns itself off and stays listed with its run, as a record; remove it when you no longer want it. In Settings → Schedules, choose **Runs: Once** and pick a date and time, or a preset such as **In 1 hour**.

## Cron and templates

`--cron` takes the standard five fields, `minute hour day-of-month month day-of-week`, or a descriptor such as `@daily` or `@hourly`, in the daemon's local time zone. `0 9 * * 1-5` is 09:00 on weekdays; `*/30 * * * *` is every half hour.

The title and prompt can use these placeholders, filled in when the schedule fires:

| Placeholder | Value |
| --- | --- |
| `{{date}}` | `2026-11-19` |
| `{{time}}` | `09:00` |
| `{{datetime}}` | `2026-11-19 09:00` |
| `{{weekday}}` | `Thursday` |
| `{{repo}}` | The repository's name |

## When schedules fire

The daemon checks for due schedules every 30 seconds. A firing up to five minutes late still runs. One missed by longer, because the daemon was stopped or the machine asleep, is skipped, and the schedule waits for its next run. A one-off is never skipped: it runs late, when the daemon is back. Each firing creates a new item, even when an earlier run's item is still open, unless the schedule limits its open runs: with `--max-open N` (in the web, At most open runs), a firing is skipped while N items it started are still open (backlog or active), and the schedule's last run says so, naming them. `--max-open 1` skips while the previous run is open; 0 removes the limit. Run now, or `wi schedule run`, ignores the limit. If the new item cannot start, for example because no deep-work capacity is free, it is still created, and the schedule's last run shows the error.

A run is the schedule's own: the daemon creates the item and starts its agent itself, then gives control back, so the item is free for you or a browser to take. When the item cannot be created, or its start stops before the prompt reaches the agent, the schedule's last run shows why, in `wi schedule` and in Settings → Schedules.

Editing or enabling a schedule computes its next run from now. Disabling it stops future firings; items it already started are unaffected, as they are when you remove it.
