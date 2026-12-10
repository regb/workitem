package wimux

import (
	"fmt"
	"io"
)

const helpMain = `wimux - the tmux client of wi

Usage:
  wimux [--json] <command> [options]
  wimux help [command]

Commands:
  switch   Enter an item's TUI agent, chosen by name or in the picker
  next     Enter the next item needing attention

wimux talks to the running wi daemon through its API. The daemon runs TUI
agents in tmux and reports where; wimux moves your tmux client there. It
never starts the daemon: run any wi command, or wi daemon start, first.

Environment:
  WI_TMUX_CLIENT  The tmux client to switch, for bindings and popups.
  WI_ID           The current item; every pane of an item's session has it.
  WI_LIST_LABELS  Comma-separated label rules, as for wi list.
  WIMUX_WI        The wi executable that runs the picker (default: wi).
  WI_API_SOCKET   Use the daemon's socket at this absolute path.

Global options:
  --json      Print the entered agent as API protojson; never attaches.
  -h, --help  Show help.
`

const helpSwitch = `wimux switch - enter an item's TUI agent

Usage:
  wimux switch [--no-agent] [--no-preview] [--label <rule>]...
  wimux switch [--take] [--item <selector>] <item>
  wimux switch [--take] --current

Without an item, runs wi pick and enters the item chosen; cancelling the
picker is not an error. Entering starts the agent in TUI mode when it is
not running (a backlog item is started), takes control when nobody else
holds it, marks the conversation read, and then switches the tmux client,
or attaches when run outside tmux.

When another client, such as a browser, controls the agent, the TUI opens
read-only. --take displaces that controller: it aborts a turn in flight and
restarts a headless agent as a TUI on the same conversation.

Options:
  --item <selector>  The item, instead of an argument.
  --current          The current item, instead of the picker.
  --take             Take control from another client.
  --no-agent         Picker: skip live agent and worktree inspection.
  --no-preview       Picker: hide the preview pane.
  --label <rule>     Picker: label rule, as for wi list; repeatable.
`

const helpNext = `wimux next - enter the next item needing attention

Usage:
  wimux next [--defer | --close [--resolution <name>]] [--label <rule>]...

Selects the item after the current one in the daemon's attention order,
wrapping at the end, and enters it as wimux switch does. The item left is
marked read unless it was explicitly marked unread.

To make the current item wait first, compose with wi:
  wi wait --until 1h && wimux next

Options:
  --defer              Move the current item to the back of the queue first.
  --close              Close the item left, once its successor is open.
  --resolution <name>  With --close: completed (default), abandoned or superseded.
  --label <rule>       Label rule, as for wi list; repeatable.
  --no-agent           Skip live agent and worktree inspection.
`

func printHelp(w io.Writer, topic string) bool {
	switch topic {
	case "":
		fmt.Fprint(w, helpMain)
	case "switch":
		fmt.Fprint(w, helpSwitch)
	case "next":
		fmt.Fprint(w, helpNext)
	default:
		return false
	}
	return true
}
