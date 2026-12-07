package model

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRuntimeProblemIsOneBoundedLine(t *testing.T) {
	if got := RuntimeProblem(nil); got != "" {
		t.Fatalf("nil: %q", got)
	}
	if got := RuntimeProblem(errors.New("driver rejected launch:\n  open log:\toperation not permitted\n")); got != "driver rejected launch: open log: operation not permitted" {
		t.Fatalf("one line: %q", got)
	}
	long := RuntimeProblem(errors.New(strings.Repeat("é", MaxRuntimeProblem)))
	if len(long) > MaxRuntimeProblem+len("…") || !utf8.ValidString(long) || !strings.HasSuffix(long, "…") {
		t.Fatalf("bounded: %d bytes, valid %v", len(long), utf8.ValidString(long))
	}
}
