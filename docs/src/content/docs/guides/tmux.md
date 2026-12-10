---
title: Use tmux
description: Enter TUI agents and navigate active work through tmux.
---

Tmux is optional. It is the human-access layer for native agent TUIs, such as Pi's or Claude's. Headless mode remains tmux-independent.

The daemon starts TUI agents in tmux and reports where each one runs: the tmux socket, session and window, and how many clients are attached. `wimux` is the tmux client: a separate program that reads that report through the daemon's API and attaches with tmux itself, from your terminal. The daemon never attaches anyone, and `wi` itself has no command that enters a terminal.

`wimux` only talks to a running daemon; it does not start one. Any `wi` command does.

## Enter an item

```bash
wimux switch auth
```

With an explicit item, `wimux switch` validates active work, has the daemon ensure its worktree and TUI agent, then attaches to the session the agent reports, or switches the current tmux client to it. Switching marks the conversation read and takes [control](../../concepts/agents/#controllers-and-observers) when nobody else holds it. If another client, such as a browser, controls the agent, the TUI opens read-only: pane input stays disabled and a status message explains how to take over. `wimux switch --take` aborts a turn in flight, replaces a headless agent with a TUI on the same conversation, and re-enables input. A switch that would abort a turn asks for `--take` instead, saying what taking control would do; that includes a turn the agent starts on its own while the switch runs, such as when a background task finishes: the switch then gives control back and leaves the agent running as it was.

Without an item, `switch` runs `wi pick`, the `fzf` picker, and enters the item chosen:

```bash
wimux switch
```

The picker shows active items first (including waiting ones), followed by backlog items in a distinct color. It initially selects the current item when that item is present. Typing a filter moves the cursor to the first match. Rows show **status, title, repository**, in that order. Status and repository widths come from the longest values in the full candidate snapshot and stay stable while filtering. The title takes the remaining list-pane width and truncates at the end rather than wrapping. Resizing the terminal or toggling the preview recalculates the title width without refreshing candidates or changing the selected item. Full titles remain searchable even when truncated. The slug stays in the details preview; older items without a title use it as a fallback. The preview uses 40% of the width on wide terminals and moves below the list on narrower terminals, adapting when resized. Press `Alt-P` to hide or show it and give the list the full window. Selecting a backlog item starts it; selecting an active item, waiting or not, is state-neutral. Unread titles are bold, and what a waiting item waits for follows its title in yellow. Either choice then enters the item's TUI.

## Navigate by attention

```bash
wimux next
wimux next --defer
wimux next --close --resolution abandoned
wi wait --until tomorrow && wimux next
wi wait --on - && wimux next
```

`next` chooses from work that currently needs attention. It is not a static tmux window rotation. `--close` closes the current item once a distinct successor is open. To make the current item wait first, run `wi wait` with any of its conditions, then `wimux next`; `wi wait --on -` picks the other item interactively.

## The agent's terminal without wimux

The terminal is the TUI agent's, and `wi` manages the agent:

```bash
wi agent status --item auth                      # the agent, with its reported terminal
wi resume --item auth --agent-mode tui           # start the agent in TUI mode
wi agent runtime stop --item auth                # stop it, disconnecting attached clients
```

None of them enters the terminal: that is `wimux switch`.

## Add tmux bindings

Add the commands you want directly to `~/.tmux.conf`:

```text
# Work-item navigation. Each binding runs in the current pane's directory so
# the current item resolves; WI_TMUX_CLIENT names the client to switch.
# Preserve tmux's built-in prefix+w and prefix+n actions.

# Pick an item in a popup. run-shell expands the client and directory first:
# display-popup passes formats in its command and -e values literally.
bind-key O run-shell -b \
  'tmux display-popup -EE -c #{q:client_name} -d #{q:pane_current_path} -w 90% -h 80% -e WI_TMUX_CLIENT=#{q:client_name} -T "wi work items" "wimux switch"'

# Next item that needs attention; defer the current one first.
# Navigation stays silent on success; tmux shows stderr on failure.
bind-key N run-shell -b -E -c "#{pane_current_path}" \
  "WI_TMUX_CLIENT=#{client_name} wimux next >/dev/null"
bind-key P run-shell -b -E -c "#{pane_current_path}" \
  "WI_TMUX_CLIENT=#{client_name} wimux next --defer >/dev/null"

# Wait menu: snooze, or wait on another item, then go to the next item.
# A snooze ends on its own when the time passes or when you next prompt the item.
bind-key W display-menu -T "Wait, then go to next" \
  "Snooze 1 hour"           1 "run-shell -b -E -c '#{pane_current_path}' 'wi wait --until 1h >/dev/null && WI_TMUX_CLIENT=#{client_name} wimux next >/dev/null'" \
  "Snooze 4 hours"          4 "run-shell -b -E -c '#{pane_current_path}' 'wi wait --until 4h >/dev/null && WI_TMUX_CLIENT=#{client_name} wimux next >/dev/null'" \
  "Snooze until tomorrow"   t "run-shell -b -E -c '#{pane_current_path}' 'wi wait --until tomorrow >/dev/null && WI_TMUX_CLIENT=#{client_name} wimux next >/dev/null'" \
  "Snooze until Monday"     m "run-shell -b -E -c '#{pane_current_path}' 'wi wait --until monday >/dev/null && WI_TMUX_CLIENT=#{client_name} wimux next >/dev/null'" \
  "" \
  "Wait on another item…"   i "run-shell -b 'tmux display-popup -EE -c #{q:client_name} -d #{q:pane_current_path} -w 90% -h 80% -e WI_TMUX_CLIENT=#{q:client_name} -T \"Wait on another item\" \"wi wait --on - && wimux next || test \\$? -eq 130\"'" \
  "" \
  "Stop waiting"            c "run-shell -b -E -c '#{pane_current_path}' 'WI_TMUX_CLIENT=#{client_name} wi wait --clear >/dev/null'"

# Close menu: close the current item with a resolution, then go to the next item.
bind-key X display-menu -T "Close, then go to next" \
  "Completed"   c "run-shell -b -E -c '#{pane_current_path}' 'WI_TMUX_CLIENT=#{client_name} wimux next --close --resolution completed >/dev/null'" \
  "Abandoned"   a "run-shell -b -E -c '#{pane_current_path}' 'WI_TMUX_CLIENT=#{client_name} wimux next --close --resolution abandoned >/dev/null'" \
  "Superseded"  s "run-shell -b -E -c '#{pane_current_path}' 'WI_TMUX_CLIENT=#{client_name} wimux next --close --resolution superseded >/dev/null'"
```

| Key | Action |
| --- | --- |
| `prefix O` | Item picker |
| `prefix N` | Next item needing attention |
| `prefix P` | Defer the current item, then next |
| `prefix W` | Wait menu: `1` snooze 1 hour, `4` 4 hours, `t` until tomorrow 09:00, `m` until Monday 09:00, `i` wait on another item (picker), `c` stop waiting |
| `prefix X` | Close menu: `c` completed, `a` abandoned, `s` superseded, then next |

The wait and close entries use tmux menus (`display-menu`, tmux 3.0 or later): press the key, then the letter shown. A snooze ends on its own when its time passes or when you next prompt the item. Waiting on an event or a pull request is left to the CLI and to agents, for example `wi wait --for` or `wi github wait`.

Reload tmux:

```bash
tmux source-file ~/.tmux.conf
```

These are ordinary tmux bindings, not a plugin. Change the keys, popup dimensions, or commands directly in your configuration. `WI_TMUX_CLIENT` tells `wimux` which client initiated the command when more than one client is attached.

For `run-shell`, `-E` redirects stderr to stdout so tmux displays failures in view mode. Redirecting ordinary stdout keeps successful navigation silent. Pickers use `display-popup -EE`; two `-E` flags close the popup on success but leave it open when selection or startup fails. A cancelled picker exits 130: `wimux switch` treats that as success, and the wait entry's `|| test $? -eq 130` does the same, so cancelling closes the popup without going anywhere.

`wi` and `wimux` read `WI_LIST_LABELS` from their own environment only; they do not load an `.envrc`. A binding that should use a directory's values can run the command through direnv, for example `direnv exec #{pane_current_path} wimux next`.

Agents the daemon starts include the directory of the daemon's `wi` executable in PATH, even if the tmux server predates its installation. This preserves the clean server environment without copying another work item’s PATH or secrets.

## Create from a prompt popup

The external `scripts/wi-tmux-new` helper takes a single-line prompt, asks Pi for a short title, then calls `wi new --title=... --start --prompt=... --json` and enters the new TUI with `wimux switch`. It requires the current item’s `WI_ID`; repository selection stays implicit. The prompt is sent unchanged, the description stays empty, and Wi derives the slug. Blank input cancels.

Install the helper from the Wi source checkout. Python 3, Pi, `wi` and `wimux` must be on PATH:

```bash
install -Dm755 scripts/wi-tmux-new ~/.local/bin/wi-tmux-new
```

Add a binding:

```text
bind-key I run-shell -b \
  'tmux display-popup -EE -c #{q:client_name} -d #{q:pane_current_path} -w 90% -h 50% -e WI_ID=#{q:WI_ID} -e WI_TMUX_CLIENT=#{q:client_name} -T "wi new prompt" "$HOME/.local/bin/wi-tmux-new"'
```

Prefix+I leaves tmux's default prefix+C customize-mode binding intact. The naming call uses your global Pi model and credentials, with tools, extensions, MCP, project configuration, and context files disabled. Its conversation is not saved. Naming failures create nothing; later startup failures retain the work item and leave the error visible in the popup. Resume never repeats the naming call or prompt.

`run-shell` expands the current item and invoking client before calling `display-popup`. The `q:` modifiers quote those values for the shell. Do not put unexpanded formats directly in `display-popup -e` or its shell command; they are passed literally.

Test the harness without an agent or tmux server using `python3 scripts/test_wi_tmux_new.py`. Test the popup environment in an isolated tmux server with `python3 scripts/test_wi_tmux_popup.py`.

## JSON does not attach

```bash
wimux --json switch auth
wimux --json next
```

JSON mode may select and ensure a target and prints its agent, including the reported terminal, but it never moves the invoking tmux client. This keeps structured commands safe for scripts.
