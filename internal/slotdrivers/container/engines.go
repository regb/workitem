package container

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// dockerEngine drives the Docker CLI, or any CLI that speaks it.
var dockerEngine = &engine{
	name:      Docker,
	kind:      "container",
	isolation: "container",
	cli:       "docker",
	mount:     true,
	pull:      true,
	run:       append([]string{"run", "--detach", "--init", "--security-opt", "no-new-privileges", "--pids-limit", pidsLimit}, slotCapabilities...),
	remove:    []string{"rm", "--force", "--volumes"},
	stop:      []string{"stop", "--timeout", "10"},
	list:      dockerList,
	state: func(ctx context.Context, d Driver, config Config, id string) (string, error) {
		out, err := d.cli(ctx, config, nil, "inspect", "--type", "container", "--format", "{{.State.Status}}", id)
		if d.isMissing(err) {
			return "missing", nil
		}
		return strings.TrimSpace(out), err
	},
	nameInUse: func(stderr string) bool { return strings.Contains(stderr, "is already in use") },
	missing: func(stderr string) bool {
		text := strings.ToLower(stderr)
		return strings.Contains(text, "no such container") || strings.Contains(text, "no such object")
	},
}

func dockerList(ctx context.Context, d Driver, config Config, filter map[string]string) ([]info, error) {
	args := []string{"ps", "--all", "--quiet", "--no-trunc"}
	keys := make([]string, 0, len(filter))
	for key := range filter {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "--filter", "label="+key+"="+filter[key])
	}
	out, err := d.cli(ctx, config, nil, args...)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(out)
	if len(ids) == 0 {
		return nil, nil
	}
	out, err = d.cli(ctx, config, nil, append([]string{"inspect", "--type", "container"}, ids...)...)
	if err != nil && !d.isMissing(err) {
		return nil, err
	}
	var inspected []struct {
		ID     string `json:"Id"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		State struct {
			Status string `json:"Status"`
		} `json:"State"`
	}
	if err := json.Unmarshal([]byte(out), &inspected); err != nil {
		return nil, fmt.Errorf("decode docker inspect: %w", err)
	}
	found := []info{}
	for _, c := range inspected {
		if matches(c.Config.Labels, filter) {
			found = append(found, info{ID: c.ID, Labels: c.Config.Labels, State: c.State.Status})
		}
	}
	return found, nil
}

// appleEngine drives Apple's container CLI: each container is a VM.
var appleEngine = &engine{
	name:      Apple,
	kind:      "vm",
	isolation: "vm",
	cli:       "container",
	// Apple's CLI shares host directories into the VM over virtiofs.
	mount:  true,
	run:    append([]string{"run", "--detach", "--init", "--progress", "none"}, slotCapabilities...),
	remove: []string{"delete", "--force"},
	stop:   []string{"stop", "--time", "10"},
	list:   appleList,
	state: func(ctx context.Context, d Driver, config Config, id string) (string, error) {
		found, err := appleContainers(ctx, d, config)
		if err != nil {
			return "", err
		}
		for _, c := range found {
			if c.ID == id {
				return c.State, nil
			}
		}
		return "missing", nil
	},
	nameInUse: func(stderr string) bool { return strings.Contains(stderr, "exists") },
	missing:   func(stderr string) bool { return strings.Contains(strings.ToLower(stderr), "not found") },
}

// appleContainers lists every container: the CLI has no label filter.
func appleContainers(ctx context.Context, d Driver, config Config) ([]info, error) {
	out, err := d.cli(ctx, config, nil, "list", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	var listed []struct {
		ID            string `json:"id"`
		Configuration struct {
			Labels map[string]string `json:"labels"`
		} `json:"configuration"`
		Status struct {
			State string `json:"state"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		return nil, fmt.Errorf("decode the container list: %w", err)
	}
	found := make([]info, 0, len(listed))
	for _, c := range listed {
		found = append(found, info{ID: c.ID, Labels: c.Configuration.Labels, State: c.Status.State})
	}
	return found, nil
}

func appleList(ctx context.Context, d Driver, config Config, filter map[string]string) ([]info, error) {
	all, err := appleContainers(ctx, d, config)
	if err != nil {
		return nil, err
	}
	found := []info{}
	for _, c := range all {
		if matches(c.Labels, filter) {
			found = append(found, c)
		}
	}
	return found, nil
}

func matches(labels, filter map[string]string) bool {
	for key, value := range filter {
		if labels[key] != value {
			return false
		}
	}
	return true
}
