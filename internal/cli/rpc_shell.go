package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// rpcShell opens a login shell in the item's slot through the API and
// connects it to this terminal: the daemon holds the shell's terminal, and
// this client relays its input, output and size.
func rpcShell(ctx context.Context, cfg Config, id string) error {
	in, inOK := cfg.Stdin.(*os.File)
	out, outOK := cfg.Stdout.(*os.File)
	if !inOK || !outOK || !terminalFile(in) || !terminalFile(out) {
		return usageErr{errors.New("workspace shell needs a terminal")}
	}
	rows, columns := windowSize(out)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := cfg.API.Workspaces.OpenTerminal(ctx, rpcRequest(cfg, &v1.OpenTerminalRequest{ItemId: id, Rows: rows, Columns: columns}))
	if err != nil {
		return err
	}
	defer stream.Close()
	if !stream.Receive() {
		if err := stream.Err(); err != nil {
			return err
		}
		return errors.New("the daemon opened no terminal")
	}
	terminal := stream.Msg().GetTerminalId()
	if terminal == "" {
		return errors.New("the daemon opened no terminal")
	}
	restore, err := rawMode(in)
	if err != nil {
		return err
	}
	defer restore()
	write := func(input []byte, rows, columns uint32) error {
		_, err := cfg.API.Workspaces.WriteTerminal(ctx, rpcRequest(cfg, &v1.WriteTerminalRequest{ItemId: id, TerminalId: terminal, Input: input, Rows: rows, Columns: columns}))
		return err
	}
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	defer signal.Stop(resized)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-resized:
				rows, columns := windowSize(out)
				_ = write(nil, rows, columns)
			}
		}
	}()
	// Input stops at the first failure to deliver it: the terminal ended,
	// which the stream reports below.
	go func() {
		buffer := make([]byte, 32<<10)
		for {
			n, err := in.Read(buffer)
			if n > 0 && write(buffer[:n], 0, 0) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var exit *v1.TerminalExit
	for stream.Receive() {
		msg := stream.Msg()
		if output := msg.GetOutput(); len(output) > 0 {
			if _, err := out.Write(output); err != nil {
				return err
			}
		}
		if e := msg.GetExit(); e != nil {
			exit = e
		}
	}
	if err := stream.Err(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	switch {
	case exit == nil:
		return errors.New("the terminal ended without an exit status")
	case exit.Error != "":
		return fmt.Errorf("the shell failed: %s", exit.Error)
	case exit.ExitCode != 0:
		return fmt.Errorf("the shell exited with status %d", exit.ExitCode)
	}
	return nil
}

// windowSize is a terminal's size, or zero when it is unknown.
func windowSize(file *os.File) (rows, columns uint32) {
	size, err := unix.IoctlGetWinsize(int(file.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0, 0
	}
	return uint32(size.Row), uint32(size.Col)
}

// rawMode puts a terminal in raw mode, as cfmakeraw does, and returns what
// restores it.
func rawMode(file *os.File) (func(), error) {
	fd := int(file.Fd())
	saved, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, fmt.Errorf("read the terminal's mode: %w", err)
	}
	raw := *saved
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &raw); err != nil {
		return nil, fmt.Errorf("set the terminal to raw mode: %w", err)
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, saved) }, nil
}
