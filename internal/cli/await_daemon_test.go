package cli

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

type infoAnswers []error

func (a *infoAnswers) GetInfo(context.Context, *connect.Request[v1.GetInfoRequest]) (*connect.Response[v1.GetInfoResponse], error) {
	answer := (*a)[0]
	if len(*a) > 1 {
		*a = (*a)[1:]
	}
	if answer != nil {
		return nil, answer
	}
	return connect.NewResponse(&v1.GetInfoResponse{ApiVersion: "1.0"}), nil
}

// A client in a slot waits for a daemon that is restarting, but not for one
// that refuses it.
func TestAwaitDaemon(t *testing.T) {
	away := connect.NewError(connect.CodeUnavailable, errors.New("connection refused"))
	refused := connect.NewError(connect.CodeUnauthenticated, errors.New("no longer valid"))
	var stderr bytes.Buffer
	if info, err := awaitDaemon(t.Context(), &infoAnswers{away, away, nil}, 10*time.Second, &stderr); err != nil || info.Msg.ApiVersion != "1.0" {
		t.Fatalf("a daemon that came back: %v %v", info, err)
	}
	if _, err := awaitDaemon(t.Context(), &infoAnswers{refused, nil}, 10*time.Second, &stderr); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("a refusal: %v", err)
	}
	if _, err := awaitDaemon(t.Context(), &infoAnswers{away}, 200*time.Millisecond, &stderr); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("a daemon that stays away: %v", err)
	}
}
