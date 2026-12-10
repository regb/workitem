package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func rpcBlockers(ctx context.Context, command string, args []string, cfg Config, jsonOut bool) error {
	action := "add"
	if command == "blocker" {
		if len(args) == 0 {
			return usageErr{errors.New("blocker requires list, add or clear")}
		}
		action, args = args[0], args[1:]
	}
	if action != "add" && action != "list" && action != "clear" {
		return usageErr{fmt.Errorf("unknown blocker action %q", action)}
	}
	fs := newFlagSet(command+" "+action, cfg.Stderr)
	selected := fs.String("item", "", "item")
	kind := fs.String("kind", "", "time, item, external or usage")
	until := fs.String("until", "", "absolute time or duration")
	on := fs.String("on", "", "blocking item")
	event := fs.String("for", "", "external event")
	fs.StringVar(event, "event", "", "external event")
	clear := fs.Bool("clear", false, "clear all blockers")
	all := fs.Bool("all", false, "clear all blockers")
	label := fs.String("label", "", "blocker label")
	then := fs.String("then", "", "message to send the agent once the blocker is cleared")
	provider := fs.String("provider", "", "usage provider")
	dropFollowUp := fs.Bool("drop-follow-up", false, "clear without sending follow-ups")
	blockerID := fs.String("blocker", "", "blocker id")
	fs.StringVar(blockerID, "id", "", "blocker id")
	var meta repeatFlag
	fs.Var(&meta, "meta", "KEY=VALUE")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return usageErr{errors.New("expected at most one item selector")}
	}
	clearing := *clear || action == "clear"
	if *all && !clearing {
		return usageErr{errors.New("--all requires blocker clear or wait --clear")}
	}
	if *all && *blockerID != "" {
		return usageErr{errors.New("pass either --id or --all, not both")}
	}
	if !clearing && *blockerID != "" {
		return usageErr{errors.New("--id requires clearing a blocker")}
	}
	if !clearing && *dropFollowUp {
		return usageErr{errors.New("--drop-follow-up requires clearing a blocker")}
	}
	if *provider != "" && *kind != "usage" {
		return usageErr{errors.New("--provider requires --kind usage")}
	}
	if (clearing || action == "list") && (*kind != "" || *until != "" || *on != "" || *event != "" || *label != "" || *then != "" || len(meta) > 0) {
		return usageErr{errors.New("blocker creation flags cannot be used when listing or clearing")}
	}
	switch *kind {
	case "": // Keep inferred kinds for the wait command and older callers.
	case "time":
		if *until == "" {
			return usageErr{errors.New("time blockers require --until")}
		}
	case "item":
		if *on == "" {
			return usageErr{errors.New("item blockers require --on")}
		}
	case "external":
		if *event == "" {
			return usageErr{errors.New("external blockers require --event or --for")}
		}
	case "usage":
		if *on != "" || *event != "" {
			return usageErr{errors.New("usage blockers take only --provider and --until")}
		}
	default:
		return usageErr{fmt.Errorf("unknown blocker kind %q", *kind)}
	}
	selector := *selected
	if fs.NArg() == 1 {
		if action == "clear" && *blockerID == "" && !*all {
			// Preserve the old positional blocker ID syntax. With --id or
			// --all, the positional argument is the documented item selector.
			*blockerID = fs.Arg(0)
		} else {
			if selector != "" {
				return usageErr{errors.New("pass an item selector or --item, not both")}
			}
			selector = fs.Arg(0)
		}
	}
	id, err := rpcSelect(ctx, cfg, selector)
	if err != nil {
		return err
	}
	if action == "list" {
		value, err := cfg.API.Items.GetItem(ctx, rpcRequest(cfg, &v1.GetItemRequest{ItemId: id}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	if clearing {
		value, err := cfg.API.Items.ClearBlocker(ctx, rpcRequest(cfg, &v1.ClearBlockerRequest{ItemId: id, BlockerId: *blockerID, ClearAll: *blockerID == "", DropFollowUp: *dropFollowUp}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	metadata, err := model.ParseBlockerMeta(meta)
	if err != nil {
		return usageErr{err}
	}
	var r *v1.AddBlockerRequest
	if *kind == "usage" {
		r = &v1.AddBlockerRequest{ItemId: id, Kind: v1.BlockerKind_BLOCKER_KIND_USAGE, Provider: *provider}
		if *until != "" {
			at, err := parseBlockUntil(time.Now(), *until)
			if err != nil {
				return usageErr{err}
			}
			r.Until = timestamp(at)
		}
	} else {
		r, err = rpcBlockerRequest(ctx, cfg, id, *until, *on, *event)
		if err != nil {
			return err
		}
	}
	if r == nil {
		// The operator cancelled the picker for --on -: nothing waits, and
		// a command chained after this one must not run.
		return pickCancelled{}
	}
	r.Label, r.Meta, r.FollowUp = *label, metadata, *then
	value, err := cfg.API.Items.AddBlocker(ctx, rpcRequest(cfg, r))
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}

// rpcBlockerRequest builds the blocker for one wait condition: a time, an
// item (- picks it interactively, leaving out the current item), or an
// external event. It returns nil when the operator cancels the picker.
func rpcBlockerRequest(ctx context.Context, cfg Config, id, until, on, event string) (*v1.AddBlockerRequest, error) {
	conditions := 0
	for _, value := range []string{until, on, event} {
		if value != "" {
			conditions++
		}
	}
	if conditions != 1 {
		return nil, usageErr{errors.New("exactly one of --until, --on or --event/--for is required")}
	}
	r := &v1.AddBlockerRequest{ItemId: id}
	switch {
	case until != "":
		at, err := parseBlockUntil(time.Now(), until)
		if err != nil {
			return nil, usageErr{err}
		}
		r.Kind = v1.BlockerKind_BLOCKER_KIND_TIME
		r.Until = timestamp(at)
	case on == "-":
		candidate, ok, err := rpcPickItem(ctx, cfg, nil, false, false, true)
		if err != nil || !ok {
			return nil, err
		}
		r.Kind = v1.BlockerKind_BLOCKER_KIND_ITEM
		r.BlockingItemId = candidate.Item.ID
	case on != "":
		r.Kind = v1.BlockerKind_BLOCKER_KIND_ITEM
		blocking, err := rpcSelect(ctx, cfg, on)
		if err != nil {
			return nil, err
		}
		r.BlockingItemId = blocking
	case event != "":
		r.Kind = v1.BlockerKind_BLOCKER_KIND_EXTERNAL
		r.Event = event
	default:
		return nil, usageErr{errors.New("one of --until, --on or --for is required")}
	}
	return r, nil
}
func rpcAttention(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	if len(args) == 0 {
		return usageErr{errors.New("attention requires queue, activity or defer")}
	}
	if args[0] == "queue" {
		return rpcList(ctx, args[1:], cfg, jsonOut)
	}
	id, err := rpcItemArgs(ctx, cfg, "attention "+args[0], args[1:])
	if err != nil {
		return err
	}
	switch args[0] {
	case "activity":
		value, err := cfg.API.Items.GetItem(ctx, rpcRequest(cfg, &v1.GetItemRequest{ItemId: id}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "read", "unread":
		value, err := cfg.API.Items.MarkRead(ctx, rpcRequest(cfg, &v1.MarkReadRequest{ItemId: id, Unread: args[0] == "unread"}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		fmt.Fprintf(cfg.Stdout, "%s: marked %s\n", id, args[0])
		return nil
	case "defer":
		value, err := cfg.API.Items.DeferItem(ctx, rpcRequest(cfg, &v1.DeferItemRequest{ItemId: id}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	return usageErr{fmt.Errorf("unknown attention action %q", args[0])}
}
func rpcSystem(ctx context.Context, command string, args []string, cfg Config, jsonOut bool) error {
	switch command {
	case "info", "version":
		return rpcInfo(ctx, command, args, cfg, jsonOut)
	case "config":
		return rpcConfig(ctx, args, cfg, jsonOut)
	case "shutdown":
		fs := newFlagSet("shutdown", cfg.Stderr)
		force := fs.Bool("force", false, "stop busy agents")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		value, err := cfg.API.System.Shutdown(ctx, rpcRequest(cfg, &v1.ShutdownRequest{Force: *force}))
		if err != nil {
			return err
		}
		value.Msg.Job, err = rpcWaitJob(ctx, cfg, value.Msg.Job, jsonOut)
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	return nil
}
func printConfigKeys(out io.Writer, prefix string, value any) error {
	if object, ok := value.(map[string]any); ok {
		for key, entry := range object {
			name := key
			if prefix != "" {
				name = prefix + "." + key
			}
			if err := printConfigKeys(out, name, entry); err != nil {
				return err
			}
		}
		return nil
	}
	_, err := fmt.Fprintln(out, prefix)
	return err
}

// pickCancelled reports a picker the operator closed without choosing.
// It exits 130, as fzf does, so callers can tell it from a failure.
type pickCancelled struct{}

func (pickCancelled) Error() string { return "no item selected" }

// rpcPick shows the picker and prints the chosen item's ID.
func rpcPick(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("pick", cfg.Stderr)
	noAgent := fs.Bool("no-agent", false, "skip fresh observations in picker")
	noPreview := fs.Bool("no-preview", false, "hide preview")
	excludeCurrent := fs.Bool("exclude-current", false, "leave out the current item")
	var labels repeatFlag
	fs.Var(&labels, "label", "label filter")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErr{errors.New("pick takes no item")}
	}
	candidate, ok, err := rpcPickItem(ctx, cfg, labels, *noAgent, *noPreview, *excludeCurrent)
	if err != nil {
		return err
	}
	if !ok {
		return pickCancelled{}
	}
	if jsonOut {
		value, err := cfg.API.Items.GetItem(ctx, rpcRequest(cfg, &v1.GetItemRequest{ItemId: candidate.Item.ID}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, true, value.Msg)
	}
	fmt.Fprintln(cfg.Stdout, candidate.Item.ID)
	return nil
}
