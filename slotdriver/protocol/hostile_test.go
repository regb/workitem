package slotprotocol

import (
	"strings"
	"testing"
)

func TestHostileRequests(t *testing.T) {
	for _, handle := range []string{"", "null", " null ", "{", "{}{}"} {
		r := Request{ProtocolVersion: Version, Operation: OperationStatus, Handle: []byte(handle)}
		if err := r.Validate(); err == nil {
			t.Errorf("accepted handle %q", handle)
		}
	}
	for _, id := range []string{"", "..", "../escape", "/escape", "a/b", "a\\b", "a\x00b", strings.Repeat("a", 65)} {
		r := Request{ProtocolVersion: Version, Operation: OperationCreate, Create: &CreateRequest{SlotID: id, Owner: "o"}}
		if err := r.Validate(); err == nil {
			t.Errorf("accepted ID %q", id)
		}
	}
	for _, exec := range []ExecRequest{
		{Argv: []string{""}}, {Argv: []string{"sh", "a\x00b"}},
		{Argv: []string{"sh"}, Argv0: "a\x00b"},
		{Argv: []string{"sh"}, Dir: "../outside"},
		{Argv: []string{"sh"}, Dir: "/a\x00b"},
		{Argv: []string{"sh"}, Env: map[string]string{"1BAD": "v"}},
		{Argv: []string{"sh"}, Env: map[string]string{"GOOD": "v\x00x"}},
	} {
		r := Request{ProtocolVersion: Version, Operation: OperationExec, Handle: []byte(`{}`), Exec: &exec}
		if err := r.Validate(); err == nil {
			t.Errorf("accepted exec %+v", exec)
		}
	}
	// Slot identity is independent of an item or claim generation.
	if err := (Request{ProtocolVersion: Version, Operation: OperationCreate, Create: &CreateRequest{SlotID: "slot-1", Owner: "o"}}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestServeRejectsHostileInputBeforeCallingDriver(t *testing.T) {
	// All unimplemented methods panic if malformed input gets through.
	for _, input := range []string{
		`{"protocol_version":1,"operation":"create","create":{"slot_id":"a","owner":"o"}}`,
		`{"protocol_version":3,"operation":"describe"} {}`,
		`{"protocol_version":3,"operation":"create","create":{"slot_id":"../escape","owner":"o"}}`,
		strings.Repeat(" ", MaxRequest+1),
	} {
		op := OperationDescribe
		if strings.Contains(input, `"create"`) {
			op = OperationCreate
		}
		code, response, _ := serve(t, fakeDriver{}, []string{op}, input, "")
		if code == 0 || response.Error == "" {
			t.Fatalf("malformed input succeeded: %d %+v", code, response)
		}
	}
	code, _, _ := serve(t, fakeDriver{}, []string{OperationExec}, "", strings.Repeat(" ", MaxRequest+1))
	if code != ExitDriverFailure {
		t.Fatalf("oversized exec: %d", code)
	}
}
