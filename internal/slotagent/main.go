package slotagent

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/regb/workitem/internal/version"
)

// Command is the wi command a slot agent runs as, in the slot.
const Command = "internal-slot-agent"

// SessionVariable names the session a slot agent is started for, which a host
// has to know to be served. It is no argument: every user of the slot's
// machine sees those.
const SessionVariable = "WI_SLOT_AGENT_SESSION"

// DefaultOrphanTimeout is how long an agent works on without its host
// before the slot stops it.
const DefaultOrphanTimeout = 24 * time.Hour

// Main runs a part of the slot agent: serve is the slot agent itself, and
// attach the relay to it on this process's stdio, which starts it when
// asked to. With --version it prints its build's version instead, which
// tells the host that this binary runs in the slot.
func Main(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(stdout, version.Current().Version)
		return 0
	}
	usage := func() int {
		fmt.Fprintf(stderr, "usage: wi %s --version | attach|serve --dir DIR [--orphan-timeout DURATION] [--start] [--replace]\n", Command)
		return 2
	}
	if len(args) == 0 || args[0] != "attach" && args[0] != "serve" {
		return usage()
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "the slot agent's directory")
	orphanTimeout := flags.Duration("orphan-timeout", DefaultOrphanTimeout, "how long to work on without the host")
	start := flags.Bool("start", false, "start the slot agent")
	replace := flags.Bool("replace", false, "end the slot agents next to it first")
	// What it runs has no use for it.
	session := os.Getenv(SessionVariable)
	_ = os.Unsetenv(SessionVariable)
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 || !filepath.IsAbs(*dir) || session == "" && (args[0] == "serve" || *start) || *orphanTimeout <= 0 {
		return usage()
	}
	var err error
	if args[0] == "serve" {
		err = serveDetached(ctx, *dir, session, *orphanTimeout, stderr)
	} else {
		if *replace {
			replaceOthers(*dir)
		}
		if *start {
			err = startDetached(*dir, session, *orphanTimeout)
		}
		if err == nil {
			err = relay(*dir, stdin, stdout)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "wi slot agent: %v\n", err)
		return 1
	}
	return 0
}
