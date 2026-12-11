package slotagent

import (
	"context"
	"fmt"
	"io"

	"github.com/regb/workitem/internal/slotchannel"
	"github.com/regb/workitem/internal/version"
)

// Command is the wi command a slot agent runs as, in the slot.
const Command = "internal-slot-agent"

// Main runs the slot agent on its stdio. With --version it prints its
// build's version instead, which tells the host that this binary runs in
// the slot.
func Main(ctx context.Context, args []string, stdin io.Reader, stdout io.WriteCloser, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(stdout, version.Current().Version)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprintf(stderr, "usage: wi %s [--version]\n", Command)
		return 2
	}
	session := slotchannel.New(stdin, stdout, stdout, false)
	if err := Serve(ctx, session); err != nil {
		fmt.Fprintf(stderr, "wi slot agent: %v\n", err)
		return 1
	}
	return 0
}
