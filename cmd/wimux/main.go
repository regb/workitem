// wimux is the tmux client of wi: it enters the terminals of TUI agents and
// navigates between items. It talks to the daemon through the public API
// only, as wi web does.
package main

import (
	"context"
	"os"

	"github.com/regb/workitem/internal/wimux"
)

func main() {
	os.Exit(wimux.Main(context.Background(), os.Args[1:]))
}
