// Command remote runs a long-lived machine reached over SSH on this host, to
// try real agents on: a container with agents installed, behind a TCP bridge
// that can be cut.
//
//	go run ./internal/slotdrivers/ssh/sshtest/cmd/remote up
//	go run ./internal/slotdrivers/ssh/sshtest/cmd/remote kill|outage|restore|status
//	go run ./internal/slotdrivers/ssh/sshtest/cmd/remote down
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
)

const usage = `usage: remote [--image IMAGE] [--port PORT] [--dir DIR] COMMAND

  up       start the machine, or start it again, and print how to use it
  kill     reset every connection to it; new ones are relayed
  outage   let nothing through, silently, until restore
  restore  end an outage
  status   say whether it is up or in an outage
  down     remove it, with everything on it

`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "remote:", err)
		os.Exit(1)
	}
}

func run() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	image := flag.String("image", "wi-sshtest-agents", "the machine's image")
	port := flag.Int("port", 22022, "the machine's port on 127.0.0.1")
	dir := flag.String("dir", filepath.Join(home, ".local", "state", "wi-ssh-remote"), "the machine's key and state")
	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), usage)
		flag.PrintDefaults()
	}
	flag.Parse()
	remote := sshtest.Remote{Dir: *dir, Port: *port}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch command := flag.Arg(0); command {
	case "up":
		if err := remote.Up(ctx, *image); err != nil {
			return fmt.Errorf("%w\nThe default image is built with:\n  scripts/build-slot-image --engine docker\n  docker build -t wi-sshtest-agents -f internal/slotdrivers/ssh/sshtest/Dockerfile.agents internal/slotdrivers/ssh/sshtest", err)
		}
		m := remote.Machine()
		fmt.Printf(`host  %v
port  %v
user  %v
key   %v

Log in:
  ssh -F /dev/null -i %[4]v -o UserKnownHostsFile=%[5]v -p %[2]v %[3]v@%[1]v

A placement profile for it:
  wi placement profile put ssh-remote --driver ssh --checkout-mode clone \
    --set host=%[1]v port=%[2]v user=%[3]v identity_file=%[4]v known_hosts=%[5]v ssh_config=/dev/null
`, m["host"], m["port"], m["user"], m["identity_file"], m["known_hosts"])
		return nil
	case "kill", "outage", "restore", "status":
		answer, err := remote.Order(command)
		if err != nil {
			return err
		}
		fmt.Println(answer)
		return nil
	case "down":
		return remote.Down(ctx)
	case "bridge":
		// The bridge's own process, which up starts.
		return remote.ServeBridge(flag.Arg(1))
	default:
		flag.Usage()
		os.Exit(2)
		return nil
	}
}
