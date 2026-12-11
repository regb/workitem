package codex

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/acp"
)

// ModelCatalog lists the models the signed-in account can use, from the
// app-server's model/list, which starts no thread.
func ModelCatalog(ctx context.Context, c Config) (protocol.ModelCatalog, error) {
	catalog := protocol.ModelCatalog{ReasoningLevels: wiLevels(), Models: []protocol.ModelOption{}}
	executable, err := exec.LookPath(c.Executable)
	if err != nil {
		return catalog, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "app-server")
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return catalog, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return catalog, err
	}
	stderr := &tail{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return catalog, err
	}
	defer func() {
		_ = stdin.Close()
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(stopGrace):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-done
		}
	}()
	conn := acp.NewConn(stdout, stdin, 256, nil)
	var init initializeResult
	if err := conn.Call(ctx, methodInitialize, map[string]any{"clientInfo": map[string]string{"name": "wi", "title": "wi", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}}, &init); err != nil {
		return catalog, fmt.Errorf("Codex did not initialize: %w %s", err, stderr.summary())
	}
	_ = conn.Notify(methodInitialized, nil)
	cursor := ""
	for page := 0; page < 10; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var result modelListResult
		if err := conn.Call(ctx, methodModelList, params, &result); err != nil {
			return catalog, fmt.Errorf("Codex model/list: %w", err)
		}
		catalog = addModels(catalog, result)
		if result.NextCursor == nil || *result.NextCursor == "" {
			break
		}
		cursor = *result.NextCursor
	}
	return catalog, nil
}

// addModels adds a model/list page to the catalog, its efforts as wi's
// reasoning levels.
func addModels(catalog protocol.ModelCatalog, result modelListResult) protocol.ModelCatalog {
	for _, m := range result.Data {
		if m.Hidden {
			continue
		}
		value := m.Model
		if value == "" {
			value = m.ID
		}
		option := protocol.ModelOption{Value: value, Label: m.DisplayName, Description: m.Description}
		for _, e := range m.SupportedReasoningEfforts {
			if level := wiReasoning(e.ReasoningEffort); level != "" && !contains(option.Levels, level) {
				option.Levels = append(option.Levels, level)
			}
		}
		option.Reasoning = len(option.Levels) > 0
		for _, modality := range m.InputModalities {
			if strings.EqualFold(modality, "image") {
				option.ImageInput = true
			}
		}
		if m.IsDefault {
			catalog.Default = value
			catalog.DefaultReasoning = wiReasoning(m.DefaultReasoningEffort)
		}
		catalog.Models = append(catalog.Models, option)
	}
	return catalog
}

// wiLevels are the reasoning levels the driver accepts: wi's whole ladder.
func wiLevels() []string {
	return append([]string(nil), protocol.ReasoningLevels...)
}
