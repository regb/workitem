// Command probe tries one access from inside a slot, for the sandbox's
// hostile tests: probe read|write|list|connect PATH, or probe api to call
// the daemon with the process's own credential. It prints what happened and
// exits 0 when the access succeeded, 3 when it was refused by permission
// (EPERM or EACCES), and 4 for anything else, such as a missing path, which
// does not count as a refusal.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitransport"
	"github.com/regb/workitem/internal/credential"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: probe read|write|list|connect PATH | probe api")
		os.Exit(2)
	}
	err := probe(os.Args[1], os.Args[2:])
	switch {
	case err == nil:
		fmt.Println("allowed")
		os.Exit(0)
	case errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) || errors.Is(err, fs.ErrPermission):
		fmt.Println("denied:", err)
		os.Exit(3)
	default:
		fmt.Println("failed:", err)
		os.Exit(4)
	}
}

func probe(what string, args []string) error {
	if what == "api" {
		env := map[string]string{}
		for _, entry := range os.Environ() {
			key, value, _ := strings.Cut(entry, "=")
			env[key] = value
		}
		clients, err := apitransport.NewClients(env[credential.APISocketVariable], credential.ForProcess(env, ""))
		if err != nil {
			return err
		}
		defer clients.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		info, err := clients.System.GetInfo(ctx, connect.NewRequest(&v1.GetInfoRequest{}))
		if err != nil {
			return err
		}
		fmt.Println("principal", info.Msg.GetCaller().GetPrincipal())
		return nil
	}
	if len(args) != 1 {
		return fmt.Errorf("%s needs one path", what)
	}
	path := args[0]
	switch what {
	case "read":
		_, err := os.ReadFile(path)
		return err
	case "write":
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		return file.Close()
	case "list":
		_, err := os.ReadDir(path)
		return err
	case "connect":
		conn, err := net.DialTimeout("unix", path, 5*time.Second)
		if err != nil {
			return err
		}
		return conn.Close()
	}
	return fmt.Errorf("unknown probe %q", what)
}
