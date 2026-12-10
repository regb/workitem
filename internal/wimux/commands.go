package wimux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/labelrules"
)

// runSwitch enters one item: the one named, the current one, or the one
// chosen in the picker.
func runSwitch(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("switch", cfg.Stderr)
	selected := fs.String("item", "", "item selector")
	take := fs.Bool("take", false, "take control from another client")
	current := fs.Bool("current", false, "enter the current item")
	noAgent := fs.Bool("no-agent", false, "picker: skip live inspection")
	noPreview := fs.Bool("no-preview", false, "picker: hide the preview")
	var labels repeatFlag
	fs.Var(&labels, "label", "picker: label rule")
	if err := parse(fs, args); err != nil {
		return err
	}
	selector := strings.TrimSpace(*selected)
	if positional := strings.TrimSpace(strings.Join(fs.Args(), " ")); positional != "" {
		if selector != "" {
			return usageErr{errors.New("pass the item either with --item or as an argument, not both")}
		}
		selector = positional
	}
	if selector != "" && *current {
		return usageErr{errors.New("--current does not take an item")}
	}
	if strings.Contains(cfg.Env["WI_TMUX_CLIENT"], "#{") {
		return usageErr{errors.New("WI_TMUX_CLIENT must be an expanded tmux client name")}
	}
	if selector == "" && !*current {
		if jsonOut {
			return usageErr{errors.New("the picker needs a terminal; pass an item or --current with --json")}
		}
		pickArgs := []string{}
		if *noAgent {
			pickArgs = append(pickArgs, "--no-agent")
		}
		if *noPreview {
			pickArgs = append(pickArgs, "--no-preview")
		}
		for _, label := range labels {
			pickArgs = append(pickArgs, "--label", label)
		}
		id, ok, err := pick(ctx, cfg, pickArgs)
		if err != nil {
			return err
		}
		if !ok {
			// Cancelling the picker is not an error, so a popup closes.
			return nil
		}
		selector = id
	}
	id, err := resolve(ctx, cfg, selector)
	if err != nil {
		return err
	}
	return open(ctx, cfg, id, *take, jsonOut)
}

// runNext moves to the next item needing attention, after the current one
// in the attention order, wrapping at the end. With --defer the item being
// left is deferred first; with --close wimux switches first and then closes
// the item it left, so the closed session is never the one being shown.
func runNext(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("next", cfg.Stderr)
	deferCurrent := fs.Bool("defer", false, "defer the current item first")
	closeCurrent := fs.Bool("close", false, "close the item left")
	resolution := fs.String("resolution", "", "with --close: completed, abandoned or superseded")
	noAgent := fs.Bool("no-agent", false, "skip live inspection")
	var labels repeatFlag
	fs.Var(&labels, "label", "label rule")
	if err := parse(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErr{errors.New("next takes label rules, not an item")}
	}
	if *deferCurrent && *closeCurrent {
		return usageErr{errors.New("pass only one of --defer or --close")}
	}
	if *resolution != "" && !*closeCurrent {
		return usageErr{errors.New("--resolution requires --close")}
	}
	wanted := v1.Resolution_RESOLUTION_COMPLETED
	if *resolution != "" {
		wanted = v1.Resolution(v1.Resolution_value["RESOLUTION_"+strings.ToUpper(*resolution)])
		if wanted == v1.Resolution_RESOLUTION_UNSPECIFIED {
			return usageErr{fmt.Errorf("invalid resolution %q; expected completed, abandoned, or superseded", *resolution)}
		}
	}
	rules, err := labelrules.Effective(configLabels(ctx, cfg), cfg.Env, labels)
	if err != nil {
		return usageErr{err}
	}
	items, err := cfg.API.Items.ListItems(ctx, request(cfg, &v1.ListItemsRequest{Order: v1.ListOrder_LIST_ORDER_ATTENTION, LabelRules: labelrules.API(rules), Inspect: !*noAgent}))
	if err != nil {
		return err
	}
	current, _ := resolve(ctx, cfg, "")
	if (*deferCurrent || *closeCurrent) && current == "" {
		return errors.New("no current work item is selected")
	}
	ring := []string{}
	for _, row := range items.Msg.Items {
		if row.GetObservation().GetNeedsAttention() {
			ring = append(ring, row.Id)
		}
	}
	selected, wrapped, inQueue := nextInRing(ring, current)
	if *closeCurrent {
		if selected == "" {
			return errors.New("no other item needs attention; close this item with wi close")
		}
		// Refuse before switching, so a refused close leaves the operator
		// where they were.
		if err := closeAllowed(ctx, cfg, current); err != nil {
			return err
		}
	}
	if *deferCurrent {
		if _, err := cfg.API.Items.DeferItem(ctx, request(cfg, &v1.DeferItemRequest{ItemId: current})); err != nil {
			return err
		}
		if !jsonOut {
			fmt.Fprintf(cfg.Stdout, "deferred current item: %s\n", current)
		}
	}
	if selected == "" {
		if !jsonOut {
			fmt.Fprintln(cfg.Stdout, "no other item needs attention")
		}
		return nil
	}
	if !jsonOut {
		fmt.Fprintf(cfg.Stdout, "switched to next NEEDS ATTENTION item: %s\n", selected)
		if wrapped {
			fmt.Fprintln(cfg.Stdout, "wrapped to the top of NEEDS ATTENTION")
		} else if !inQueue && current != "" {
			fmt.Fprintln(cfg.Stdout, "current item is outside NEEDS ATTENTION; started at the top")
		}
	}
	if err := open(ctx, cfg, selected, false, jsonOut); err != nil {
		return err
	}
	if *closeCurrent {
		closed, err := cfg.API.Lifecycle.CloseItem(ctx, request(cfg, &v1.CloseItemRequest{ItemId: current, Resolution: wanted, ConfirmAttachedTerminal: true}))
		if err == nil {
			err = waitJob(ctx, cfg, closed.Msg.Job)
		}
		if err != nil {
			return fmt.Errorf("switched, but closing %s failed: %w", current, err)
		}
		if !jsonOut {
			fmt.Fprintf(cfg.Stdout, "closed previous item: %s\n", current)
		}
	}
	return nil
}

// configLabels reads list.labels from the daemon's effective configuration.
// A client that cannot read it navigates without those defaults.
func configLabels(ctx context.Context, cfg Config) []string {
	response, err := cfg.API.System.GetConfig(ctx, request(cfg, &v1.GetConfigRequest{}))
	if err != nil {
		return nil
	}
	var tree struct {
		List struct {
			Labels []string `json:"labels"`
		} `json:"list"`
	}
	if json.Unmarshal([]byte(response.Msg.ConfigJson), &tree) != nil {
		return nil
	}
	return tree.List.Labels
}

// nextInRing picks the item after current in the attention ring, never
// current itself. wrapped reports passing the end; inQueue whether current
// was in the ring at all. An empty result means no other item qualifies.
func nextInRing(ring []string, current string) (selected string, wrapped, inQueue bool) {
	at := -1
	for i, id := range ring {
		if id == current {
			at = i
			break
		}
	}
	if at < 0 {
		if len(ring) > 0 {
			return ring[0], false, false
		}
		return "", false, false
	}
	if len(ring) < 2 {
		return "", false, true
	}
	next := (at + 1) % len(ring)
	return ring[next], next == 0, true
}

// closeAllowed refuses a close that would fail after switching away: a busy
// agent, or uncommitted changes that are not just copies of attachments.
func closeAllowed(ctx context.Context, cfg Config, id string) error {
	agent, err := cfg.API.Agents.GetAgent(ctx, request(cfg, &v1.GetAgentRequest{ItemId: id}))
	if err != nil {
		return err
	}
	if agent.Msg.GetAgent().GetStatus() == v1.AgentStatus_AGENT_STATUS_BUSY {
		return errors.New("the current agent is working; stop it first, or close with wi close --force")
	}
	changes, err := cfg.API.Workspaces.GetUncommittedChanges(ctx, request(cfg, &v1.GetUncommittedChangesRequest{ItemId: id}))
	if err != nil {
		return err
	}
	if files := changes.Msg.GetFiles(); len(files) > 0 {
		return fmt.Errorf("the current checkout has uncommitted changes (%s); commit them or close with wi close --commit-changes", strings.Join(files, ", "))
	}
	return nil
}
