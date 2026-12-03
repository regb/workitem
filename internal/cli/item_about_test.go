package cli

import (
	"bytes"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func TestShowItemAboutAndJSON(t *testing.T) {
	f := newClientFixture(t)
	target := f.create(t, "Target")
	f.cfg.Stdin = strings.NewReader("---\ntitle: Follow-up\n---\nCheck {{target.id}}")
	f.run(t, "prompt", "add", "follow-up", "--stdin")
	var created v1.CreateItemResponse
	f.decode(t, f.run(t, "new", "--about", target.Id, "--prompt-template", "follow-up", "--json"), &created)
	var shown v1.GetItemResponse
	raw := f.run(t, "show", created.Item.Id, "--json")
	f.decode(t, raw, &shown)
	if shown.Item.About.GetItemId() != target.Id || shown.Item.About.GetRevision() != "" || !strings.Contains(raw, "\"about\"") || !strings.Contains(raw, "\"item_id\"") {
		t.Fatalf("about JSON: %s", raw)
	}
	if out := f.run(t, "show", created.Item.Id); !strings.Contains(out, "About item: "+target.Id) || strings.Contains(out, "About revision:") {
		t.Fatalf("head about output: %s", out)
	}
	if out := f.run(t, "show", target.Id); strings.Contains(out, "About item:") {
		t.Fatalf("ordinary item output: %s", out)
	}
	var out bytes.Buffer
	if err := renderItem(&out, &v1.Item{About: &v1.ItemAbout{ItemId: target.Id, Revision: "r3"}}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "About revision: r3") {
		t.Fatalf("revision about output: %s", &out)
	}
}
