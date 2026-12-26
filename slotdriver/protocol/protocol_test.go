package slotprotocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	valid := []Request{
		{ProtocolVersion: Version, Operation: OperationDescribe},
		{ProtocolVersion: Version, Operation: OperationCreate, Create: &CreateRequest{SlotID: "a-1", Owner: "o", ItemID: "i", Mounts: []Mount{{Path: "/x"}}}},
		{ProtocolVersion: Version, Operation: OperationExec, Handle: json.RawMessage(`{}`), Exec: &ExecRequest{Argv: []string{"true"}, Env: map[string]string{"A_1": "x"}}},
		{ProtocolVersion: Version, Operation: OperationList, Owner: "o"},
	}
	for _, request := range valid {
		if err := request.Validate(); err != nil {
			t.Errorf("Validate(%+v) = %v", request, err)
		}
	}
	invalid := []Request{
		{ProtocolVersion: Version + 1, Operation: OperationConfigValidate},
		{ProtocolVersion: Version, Operation: "bogus"},
		{ProtocolVersion: Version, Operation: OperationCreate},
		{ProtocolVersion: Version, Operation: OperationCreate, Create: &CreateRequest{SlotID: "Upper", Owner: "o", ItemID: "i"}},
		{ProtocolVersion: Version, Operation: OperationCreate, Create: &CreateRequest{SlotID: "a/b", Owner: "o", ItemID: "i"}},
		{ProtocolVersion: Version, Operation: OperationCreate, Create: &CreateRequest{SlotID: "a", Owner: "o", ItemID: "i", Mounts: []Mount{{Path: "relative"}}}},
		{ProtocolVersion: Version, Operation: OperationStatus},
		{ProtocolVersion: Version, Operation: OperationList},
		{ProtocolVersion: Version, Operation: OperationExec, Handle: json.RawMessage(`{}`), Exec: &ExecRequest{}},
		{ProtocolVersion: Version, Operation: OperationExec, Handle: json.RawMessage(`{}`), Exec: &ExecRequest{Argv: []string{"x"}, Env: map[string]string{"A=B": "x"}}},
	}
	for _, request := range invalid {
		if err := request.Validate(); err == nil {
			t.Errorf("Validate(%+v) succeeded", request)
		}
	}
}

type fakeDriver struct {
	Driver
	failCreate bool
}

func (fakeDriver) Describe() Description { return Description{Name: "fake"} }
func (f fakeDriver) Create(_ context.Context, _ json.RawMessage, r CreateRequest) (Slot, error) {
	if f.failCreate {
		return Slot{}, errors.New("no capacity")
	}
	return Slot{Handle: json.RawMessage(`{"id":"` + r.SlotID + `"}`), Root: "/r", Platform: Platform{OS: "linux", Arch: "arm64"}}, nil
}
func (fakeDriver) Exec(_ context.Context, _ json.RawMessage, _ json.RawMessage, r ExecRequest, stdio Stdio) (int, error) {
	if r.Argv[0] == "driver-fails" {
		return 0, errors.New("transport lost")
	}
	stdio.Stdout.Write([]byte(strings.Join(r.Argv, " ")))
	return 3, nil
}

func serve(t *testing.T, driver Driver, args []string, input string, env string) (int, Response, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Serve(context.Background(), driver, args, strings.NewReader(env), Stdio{Stdin: strings.NewReader(input), Stdout: &stdout, Stderr: &stderr})
	var response Response
	if args[0] != OperationExec {
		if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
			t.Fatalf("response %q: %v", stdout.String(), err)
		}
		return code, response, stderr.String()
	}
	return code, response, stdout.String() + stderr.String()
}

func TestServe(t *testing.T) {
	code, response, _ := serve(t, fakeDriver{}, []string{OperationDescribe}, `{"protocol_version":3,"operation":"describe"}`, "")
	if code != 0 || response.Description == nil || response.Description.Name != "fake" {
		t.Fatalf("describe = %d %+v", code, response)
	}
	code, response, _ = serve(t, fakeDriver{}, []string{OperationCreate}, `{"protocol_version":3,"operation":"create","create":{"slot_id":"b","owner":"o","item_id":"i"}}`, "")
	if code != 0 || response.Slot == nil || string(response.Slot.Handle) != `{"id":"b"}` {
		t.Fatalf("create = %d %+v", code, response)
	}
	code, response, _ = serve(t, fakeDriver{failCreate: true}, []string{OperationCreate}, `{"protocol_version":3,"operation":"create","create":{"slot_id":"b","owner":"o","item_id":"i"}}`, "")
	if code == 0 || response.Error != "no capacity" || response.ProtocolVersion != Version {
		t.Fatalf("failed create = %d %+v", code, response)
	}
	code, response, _ = serve(t, fakeDriver{}, []string{OperationStatus}, `{"protocol_version":3,"operation":"create","create":{"slot_id":"b","owner":"o","item_id":"i"}}`, "")
	if code == 0 || !strings.Contains(response.Error, "does not match") {
		t.Fatalf("mismatched operation = %d %+v", code, response)
	}
	code, response, _ = serve(t, fakeDriver{}, []string{OperationDescribe}, `{"protocol_version":9,"operation":"describe"}`, "")
	if code != 0 || response.ProtocolVersion != Version || len(response.Description.Protocols) != len(Versions) {
		t.Fatalf("describe to a newer wi = %d %+v", code, response)
	}
	code, response, _ = serve(t, fakeDriver{}, []string{OperationList}, `{"protocol_version":9,"operation":"list","owner":"o"}`, "")
	if code == 0 || response.Error == "" || response.ProtocolVersion != Version {
		t.Fatalf("wrong version = %d %+v", code, response)
	}
}

func TestServeExec(t *testing.T) {
	request := `{"protocol_version":3,"operation":"exec","handle":{},"exec":{"argv":["echo","hi"]}}`
	code, _, output := serve(t, fakeDriver{}, []string{OperationExec}, "", request)
	if code != 3 || output != "echo hi" {
		t.Fatalf("exec = %d %q", code, output)
	}
	code, _, output = serve(t, fakeDriver{}, []string{OperationExec}, "", `{"protocol_version":3,"operation":"exec","handle":{},"exec":{"argv":["driver-fails"]}}`)
	if code != ExitDriverFailure || !strings.Contains(output, "transport lost") {
		t.Fatalf("driver failure = %d %q", code, output)
	}
	if code, _, _ = serve(t, fakeDriver{}, []string{OperationExec}, "", "not json"); code != ExitDriverFailure {
		t.Fatalf("invalid request exited %d", code)
	}
}
