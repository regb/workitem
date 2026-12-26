package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"google.golang.org/protobuf/types/known/structpb"
)

func rpcPlacement(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	if len(args) == 0 {
		return usageErr{errors.New("usage: wi placement profile list|add|put|remove, or wi placement drivers")}
	}
	if args[0] == "doctor" || args[0] == "collect" {
		return rpcPlacementMaintenance(ctx, args, cfg, jsonOut)
	}
	if args[0] == "default" {
		return rpcPlacementDefault(ctx, args[1:], cfg, jsonOut)
	}
	if args[0] == "drivers" {
		if len(args) > 2 {
			return usageErr{errors.New("usage: wi placement drivers [DRIVER]")}
		}
		value, err := cfg.API.Placements.ListSlotDrivers(ctx, rpcRequest(cfg, &v1.ListSlotDriversRequest{}))
		if err != nil {
			return err
		}
		if len(args) == 2 {
			i := slices.IndexFunc(value.Msg.Drivers, func(d *v1.SlotDriver) bool { return d.Name == args[1] })
			if i < 0 {
				return fmt.Errorf("no slot driver %q", args[1])
			}
			value.Msg.Drivers = value.Msg.Drivers[i : i+1]
			if !jsonOut {
				return renderDriver(cfg.Stdout, value.Msg.Drivers[0])
			}
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	if args[0] != "profile" {
		return usageErr{fmt.Errorf("unknown placement command %q", args[0])}
	}
	args = args[1:]
	action := "list"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	switch action {
	case "list":
		if len(args) != 0 {
			return usageErr{errors.New("usage: wi placement profile list")}
		}
		value, err := cfg.API.Placements.ListPlacementProfiles(ctx, rpcRequest(cfg, &v1.ListPlacementProfilesRequest{}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "add", "put", "remove":
	default:
		return usageErr{fmt.Errorf("unknown placement profile action %q", action)}
	}
	fs := newFlagSet("placement profile "+action, cfg.Stderr)
	var driver, label, checkout, isolation string
	var settings, secretSettings, passEnvironment repeatFlag
	var poolLimit, warmLimit uint
	var orphanTimeout time.Duration
	if action != "remove" {
		fs.UintVar(&poolLimit, "pool-limit", 0, "most slots the profile keeps at once; 0 for no limit")
		fs.UintVar(&warmLimit, "warm-limit", 0, "most released slots the profile keeps warm per repository; 0 for none (default 4)")
		fs.DurationVar(&orphanTimeout, "orphan-timeout", 0, "how long an agent in a slot out of reach works on before the slot stops it, such as 12h (default 24h)")
		fs.StringVar(&driver, "driver", "host", "slot driver")
		fs.StringVar(&label, "label", "", "label")
		fs.StringVar(&checkout, "checkout-mode", "", "checkout mode")
		fs.StringVar(&isolation, "isolation", "", "isolation policy")
		fs.Var(&passEnvironment, "pass-environment", "environment variable name; repeatable")
		fs.Var(&settings, "set", "driver config KEY=VALUE; repeatable")
		fs.Var(&secretSettings, "set-secret", "driver config KEY=SECRET, the name of a secret the daemon stores; repeatable")
	}
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 || (action == "remove" && fs.NArg() != 1) {
		return usageErr{errors.New("placement profile action requires a name")}
	}
	name := fs.Arg(0)
	values := map[string]any{}
	settings = append(settings, fs.Args()[1:]...)
	types := map[string]string{}
	if len(settings) > 0 {
		types = settingTypes(ctx, cfg, driver)
	}
	for _, entry := range settings {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return usageErr{errors.New("placement profile settings use KEY=VALUE")}
		}
		parsed, err := parseSetting(types[key], value)
		if err != nil {
			return usageErr{fmt.Errorf("setting %s: %w", key, err)}
		}
		values[key] = parsed
	}
	for _, entry := range secretSettings {
		key, secret, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" || !model.ValidSecretName(secret) {
			return usageErr{errors.New("--set-secret uses KEY=SECRET, the name of a secret set with wi secret set")}
		}
		values[key] = slotprotocol.SecretReference(secret)
	}
	current, err := cfg.API.Placements.ListPlacementProfiles(ctx, rpcRequest(cfg, &v1.ListPlacementProfilesRequest{}))
	if err != nil {
		return err
	}
	if action == "remove" {
		value, err := cfg.API.Placements.DeletePlacementProfile(ctx, rpcRequest(cfg, &v1.DeletePlacementProfileRequest{Name: name, ExpectedRevision: &current.Msg.Revision}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	// The profile's environment is changed with wi env --place, and kept
	// when the profile is put again.
	env, secretNames := map[string]string{}, map[string]string{}
	for _, profile := range current.Msg.Profiles {
		if profile.Name != name {
			continue
		}
		if action == "add" {
			return usageErr{fmt.Errorf("placement profile %q already exists; use put to replace it", name)}
		}
		env, secretNames = profile.Environment, profile.EnvironmentSecrets
	}
	config, err := structpb.NewStruct(values)
	if err != nil {
		return err
	}
	profile := &v1.PlacementProfile{Name: name, Driver: driver, Label: label, Config: config, PassEnvironment: passEnvironment, Environment: env, EnvironmentSecrets: secretNames, CheckoutMode: checkout, Isolation: isolation, PoolLimit: uint32(min(poolLimit, 1<<31))}
	if visitedFlags(fs)["warm-limit"] {
		limit := uint32(min(warmLimit, 1<<31))
		profile.WarmLimit = &limit
	}
	if visitedFlags(fs)["orphan-timeout"] {
		if orphanTimeout < time.Second || orphanTimeout > model.MaxOrphanTimeout {
			return usageErr{fmt.Errorf("--orphan-timeout must be between 1s and %s", model.MaxOrphanTimeout)}
		}
		seconds := uint32(orphanTimeout / time.Second)
		profile.OrphanTimeoutSeconds = &seconds
	}
	value, err := cfg.API.Placements.PutPlacementProfile(ctx, rpcRequest(cfg, &v1.PutPlacementProfileRequest{Profile: profile, ExpectedRevision: &current.Msg.Revision}))
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}

// settingTypes are the types a driver gives its settings. A driver that
// describes none, or cannot be asked, leaves values to be read as they look.
func settingTypes(ctx context.Context, cfg Config, driver string) map[string]string {
	types := map[string]string{}
	listed, err := cfg.API.Placements.ListSlotDrivers(ctx, rpcRequest(cfg, &v1.ListSlotDriversRequest{}))
	if err != nil {
		return types
	}
	for _, d := range listed.Msg.Drivers {
		if d.Name == driver {
			for _, setting := range d.Settings {
				types[setting.Name] = setting.Type
			}
		}
	}
	return types
}

// parseSetting reads a setting's value from the command line: as JSON, or,
// for the types that have one, in a plainer form. A string is taken as it is.
func parseSetting(kind, value string) (any, error) {
	var parsed any
	isJSON := json.Unmarshal([]byte(value), &parsed) == nil
	switch kind {
	case slotprotocol.TypeString:
		return value, nil
	case slotprotocol.TypeInteger:
		if n, ok := parsed.(float64); !isJSON || !ok || n != float64(int64(n)) {
			return nil, fmt.Errorf("%q is not an integer", value)
		}
	case slotprotocol.TypeBoolean:
		if _, ok := parsed.(bool); !isJSON || !ok {
			return nil, fmt.Errorf("%q is not true or false", value)
		}
	case slotprotocol.TypeList:
		if _, ok := parsed.([]any); isJSON && ok {
			return parsed, nil
		}
		list := []any{}
		for _, entry := range strings.Split(value, ",") {
			if entry = strings.TrimSpace(entry); entry != "" {
				list = append(list, entry)
			}
		}
		return list, nil
	case slotprotocol.TypeMap:
		if _, ok := parsed.(map[string]any); isJSON && ok {
			return parsed, nil
		}
		entries := map[string]any{}
		for _, entry := range strings.Split(value, ",") {
			name, text, ok := strings.Cut(entry, "=")
			if name = strings.TrimSpace(name); !ok || name == "" {
				return nil, fmt.Errorf("%q is neither a JSON object nor NAME=VALUE,...", value)
			}
			entries[name] = strings.TrimSpace(text)
		}
		return entries, nil
	default:
		if !isJSON {
			return value, nil
		}
	}
	return parsed, nil
}

// isolationClaim says how much a driver isolates and on whose word.
func isolationClaim(d *v1.SlotDriver) string {
	if d.BuiltIn || d.Isolation == "" {
		return d.Isolation
	}
	return d.Isolation + ", says its executable"
}

func renderDrivers(w io.Writer, drivers []*v1.SlotDriver) error {
	table := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tFROM\tISOLATION\tAGENTS\tSLOTS")
	for _, d := range drivers {
		from := "wi"
		if !d.BuiltIn {
			from = "configuration"
		}
		if d.Error != "" {
			fmt.Fprintf(table, "%s\t%s\t%s\n", d.Name, from, d.Error)
			continue
		}
		agents, slots := "headless", "new for each claim"
		if d.Tty {
			agents = "headless, terminal"
		}
		if d.Stop && d.Persistent {
			slots = "reused"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", d.Name, from, isolationClaim(d), agents, slots)
	}
	return table.Flush()
}

func renderDriver(w io.Writer, d *v1.SlotDriver) error {
	if err := renderDrivers(w, []*v1.SlotDriver{d}); err != nil || d.Error != "" {
		return err
	}
	if len(d.Settings) == 0 {
		_, err := fmt.Fprintln(w, "\nIt describes no settings.")
		return err
	}
	fmt.Fprintln(w)
	table := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(table, "SETTING\tTYPE\tDESCRIPTION")
	for _, setting := range d.Settings {
		kind, description := setting.Type, setting.Description
		if setting.Secret {
			kind = "secret"
		}
		if setting.Required {
			kind += ", required"
		}
		if len(setting.Values) > 0 {
			description += ": " + strings.Join(setting.Values, ", ")
		}
		fmt.Fprintf(table, "%s\t%s\t%s\n", setting.Name, kind, description)
	}
	return table.Flush()
}
