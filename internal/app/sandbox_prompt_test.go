package app

import (
	"strings"
	"testing"

	"github.com/regb/workitem/internal/model"
)

func TestSandboxedAgentsAreToldWhatRefusesThem(t *testing.T) {
	placed := func(driver, isolation, transport string) model.Manifest {
		return model.Manifest{ID: "01ITEM", Checkout: model.Checkout{Claim: &model.WorkspaceClaim{Placement: &model.Placement{Profile: "box", Driver: driver, Isolation: isolation, DriverIsolation: isolation, Transport: transport}}}}
	}
	sandboxed := placed("seatbelt", "process", model.TransportDirect)
	for _, want := range []string{`"box"`, "Operation not permitted", "wi placement drivers seatbelt", "wi move --place local --item 01ITEM"} {
		if prompt := appendSystemPrompt("configured", sandboxed); !strings.Contains(prompt, want) {
			t.Errorf("a sandboxed agent's prompt lacks %q:\n%s", want, prompt)
		}
	}
	if note := SandboxRefusal(sandboxed, "open /tmp/x: Operation not permitted"); !strings.Contains(note, "wi move --place local") {
		t.Errorf("refusal: %q", note)
	}
	if note := SandboxRefusal(sandboxed, "2 tests failed"); note != "" {
		t.Errorf("an ordinary failure: %q", note)
	}
	for _, other := range []model.Manifest{{ID: "01HOST"}, placed("docker", "container", model.TransportRelayed)} {
		if strings.Contains(appendSystemPrompt("", other), "sandbox") || SandboxRefusal(other, "Operation not permitted") != "" {
			t.Errorf("an item outside a sandbox is told of one: %+v", other)
		}
	}
}
