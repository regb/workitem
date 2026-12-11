package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// maxSecretInput bounds what wi secret set reads: the daemon refuses more
// than 16 KiB anyway.
const maxSecretInput = 64 << 10

// rpcSecret manages the daemon's secrets. A value is read from standard
// input, never from the command line, where other processes could read it.
func rpcSecret(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	usage := usageErr{errors.New("usage: wi secret set NAME (value on standard input) | wi secret list | wi secret delete NAME")}
	if len(args) == 0 {
		return usage
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return usage
		}
		value, err := cfg.API.Secrets.ListSecrets(ctx, rpcRequest(cfg, &v1.ListSecretsRequest{}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, value.Msg)
		}
		return renderSecrets(cfg, value.Msg.Secrets)
	case "set":
		if len(args) != 2 {
			return usage
		}
		secret, err := readSecretValue(cfg)
		if err != nil {
			return err
		}
		value, err := cfg.API.Secrets.SetSecret(ctx, rpcRequest(cfg, &v1.SetSecretRequest{Name: args[1], Value: secret}))
		clear(secret)
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, value.Msg)
		}
		_, err = fmt.Fprintf(cfg.Stdout, "secret %s set\n", value.Msg.Secret.GetName())
		return err
	case "delete", "remove", "rm":
		if len(args) != 2 {
			return usage
		}
		value, err := cfg.API.Secrets.DeleteSecret(ctx, rpcRequest(cfg, &v1.DeleteSecretRequest{Name: args[1]}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, value.Msg)
		}
		_, err = fmt.Fprintf(cfg.Stdout, "secret %s deleted\n", args[1])
		return err
	}
	return usageErr{fmt.Errorf("unknown secret command %q", args[0])}
}

// readSecretValue reads a secret's value from standard input: one line,
// without echo, from a terminal; all of it otherwise.
func readSecretValue(cfg Config) ([]byte, error) {
	if cfg.Stdin == nil {
		return nil, usageErr{errors.New("wi secret set reads the value on standard input")}
	}
	if in, ok := cfg.Stdin.(*os.File); ok && terminalFile(in) {
		fmt.Fprint(cfg.Stderr, "Value (not echoed): ")
		restore, err := noEcho(in)
		if err != nil {
			return nil, err
		}
		line, err := bufio.NewReaderSize(in, 4096).ReadBytes('\n')
		restore()
		fmt.Fprintln(cfg.Stderr)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return line, nil
	}
	value, err := io.ReadAll(io.LimitReader(cfg.Stdin, maxSecretInput+1))
	if err != nil {
		return nil, err
	}
	if len(value) > maxSecretInput {
		return nil, usageErr{fmt.Errorf("the value is more than %d bytes", maxSecretInput)}
	}
	return value, nil
}

// noEcho stops a terminal echoing what is typed, and returns what restores
// it.
func noEcho(file *os.File) (func(), error) {
	fd := int(file.Fd())
	saved, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, fmt.Errorf("read the terminal's mode: %w", err)
	}
	quiet := *saved
	quiet.Lflag &^= unix.ECHO
	quiet.Lflag |= unix.ICANON | unix.ECHONL
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &quiet); err != nil {
		return nil, fmt.Errorf("turn the terminal's echo off: %w", err)
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, saved) }, nil
}

// renderSecrets lists secrets with when they were set, and warns of those
// set more than about eleven months ago: a setup-token lasts a year.
func renderSecrets(cfg Config, secrets []*v1.Secret) error {
	if len(secrets) == 0 {
		_, err := fmt.Fprintln(cfg.Stdout, "no secrets")
		return err
	}
	for _, secret := range secrets {
		at := "unknown (malformed; set it again)"
		if secret.SetAt != nil {
			at = secret.SetAt.AsTime().Local().Format(time.DateTime)
		}
		fmt.Fprintf(cfg.Stdout, "%s\tset %s\n", secret.Name, at)
	}
	for _, secret := range secrets {
		if secret.Old {
			fmt.Fprintf(cfg.Stderr, "warning: secret %s was set more than eleven months ago; a setup-token lasts a year: replace it with wi secret set %s\n", secret.Name, secret.Name)
		}
	}
	return nil
}
