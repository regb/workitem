package daemonapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"connectrpc.com/connect"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	"github.com/regb/workitem/internal/app"
)

// openTerminal is a terminal an API client opened, which only that client
// may write to.
type openTerminal struct {
	owner, item string
	terminal    *app.SlotTerminal
}

// terminalOwner is who may write to a terminal: the client that opened it
// (a principal, and wi web's tab), and the user wi web acts for.
func terminalOwner(ctx context.Context) string {
	who := caller(ctx)
	return who.client + "\x00" + who.label
}

// maxTerminalSize bounds a terminal's rows and columns.
const maxTerminalSize = 1000

func (s *Server) OpenTerminal(ctx context.Context, req *connect.Request[v1.OpenTerminalRequest], stream *connect.ServerStream[v1.OpenTerminalResponse]) error {
	if err := s.authorize(ctx, corev1connect.WorkspaceServiceOpenTerminalProcedure, requestItem(corev1connect.WorkspaceServiceOpenTerminalProcedure, req.Msg)); err != nil {
		return err
	}
	r := req.Msg
	if r.Rows > maxTerminalSize || r.Columns > maxTerminalSize {
		return invalid(fmt.Sprintf("a terminal is at most %d rows and columns", maxTerminalSize))
	}
	item, err := s.requireActive(ctx, r.ItemId)
	if err != nil {
		return err
	}
	terminal, err := s.App.OpenSlotTerminal(ctx, item.ID, uint16(r.Rows), uint16(r.Columns))
	if err != nil {
		return rpcError(err)
	}
	defer terminal.Close()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return rpcError(err)
	}
	id := hex.EncodeToString(nonce[:])
	s.terminals.Store(id, &openTerminal{owner: terminalOwner(ctx), item: item.ID, terminal: terminal})
	defer s.terminals.Delete(id)
	// The client going away, or the daemon stopping, ends the shell, which
	// ends the reads below.
	stop := context.AfterFunc(ctx, func() { _ = terminal.Close() })
	defer stop()
	if err := stream.Send(&v1.OpenTerminalResponse{Event: &v1.OpenTerminalResponse_TerminalId{TerminalId: id}}); err != nil {
		return err
	}
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := terminal.Read(buffer)
		if n > 0 {
			if err := stream.Send(&v1.OpenTerminalResponse{Event: &v1.OpenTerminalResponse_Output{Output: append([]byte(nil), buffer[:n]...)}}); err != nil {
				return err
			}
		}
		if readErr != nil {
			break
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	code, err := terminal.Wait()
	exit := &v1.TerminalExit{ExitCode: int32(code)}
	if err != nil && !errors.Is(err, context.Canceled) {
		exit.Error = err.Error()
	}
	return stream.Send(&v1.OpenTerminalResponse{Event: &v1.OpenTerminalResponse_Exit{Exit: exit}})
}

func (s *Server) WriteTerminal(ctx context.Context, req *connect.Request[v1.WriteTerminalRequest]) (*connect.Response[v1.WriteTerminalResponse], error) {
	r := req.Msg
	if len(r.Input) > 64<<10 {
		return nil, invalid("terminal input is at most 64 KiB")
	}
	if r.Rows > maxTerminalSize || r.Columns > maxTerminalSize {
		return nil, invalid(fmt.Sprintf("a terminal is at most %d rows and columns", maxTerminalSize))
	}
	value, ok := s.terminals.Load(r.TerminalId)
	open, _ := value.(*openTerminal)
	if !ok || open.owner != terminalOwner(ctx) || open.item != r.ItemId {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such open terminal"))
	}
	select {
	case <-open.terminal.Done():
		return nil, connect.NewError(connect.CodeNotFound, errors.New("the terminal has ended"))
	default:
	}
	if r.Rows > 0 && r.Columns > 0 {
		if err := open.terminal.Resize(uint16(r.Rows), uint16(r.Columns)); err != nil {
			return nil, rpcError(err)
		}
	}
	if len(r.Input) > 0 {
		if _, err := open.terminal.Write(r.Input); err != nil {
			return nil, rpcError(err)
		}
	}
	return response(&v1.WriteTerminalResponse{}, nil)
}
