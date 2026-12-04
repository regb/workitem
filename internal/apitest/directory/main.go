// Command directory exposes the non-isolating directory driver for API tests.
// It appends every exec's argv to ExecLog in the configured directory, so a
// test can tell that a process ran through the driver rather than on the host.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/slotdrivers/directory"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// ExecLog matches apitest.DirectoryExecLog.
const ExecLog = "exec.log"

type logged struct{ directory.Driver }

func (d logged) Exec(ctx context.Context, raw, handle json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	var config directory.Config
	if json.Unmarshal(raw, &config) == nil && filepath.IsAbs(config.Dir) {
		if file, err := os.OpenFile(filepath.Join(config.Dir, ExecLog), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600); err == nil {
			fmt.Fprintln(file, strings.Join(request.Argv, " "))
			file.Close()
		}
	}
	return d.Driver.Exec(ctx, raw, handle, request, stdio)
}

func main() { slotprotocol.Main(context.Background(), logged{}, os.Args[1:]) }
