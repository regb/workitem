package coordinator

import (
	"github.com/regb/workitem/internal/model"
	"strings"
	"testing"
)

func TestPromptGraphAtomicUpdatesAndForcedDeletion(t *testing.T) {
	db, _ := itemDatabase(t)
	put := func(name, body string) error {
		_, err := db.PutPromptTemplate(model.PromptTemplate{Name: name, Content: body}, 0)
		return err
	}
	for _, v := range []struct{ name, body string }{{"leaf", "body"}, {"middle", `{{include "leaf"}}`}, {"root", `{{include "middle"}}`}, {"outer", `{{include "root"}}`}} {
		if err := put(v.name, v.body); err != nil {
			t.Fatal(err)
		}
	}
	// Four edges would exceed the limit, including for an existing includer.
	if err := put("leaf", `{{include "middle"}}`); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatal(err)
	}
	if err := put("extra", "extra"); err != nil {
		t.Fatal(err)
	}
	if err := put("leaf", `{{include "extra"}}`); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatal(err)
	}
	leaf, _, err := db.PromptTemplate("", "leaf", true)
	if err != nil || leaf.Content != "body" || leaf.Revision != 1 {
		t.Fatal(leaf, err)
	}
	if err := db.DeletePromptTemplate("", "leaf", 0); err == nil || !strings.Contains(err.Error(), "outer") {
		t.Fatal(err)
	}
	if err := db.DeletePromptTemplate("", "leaf", 0, true); err != nil {
		t.Fatal(err)
	}
	if err := put("unrelated", "okay"); err != nil {
		t.Fatal(err)
	}
	// Refusal still sees dependencies in a graph made incomplete by force.
	if err := db.DeletePromptTemplate("", "middle", 0); err == nil {
		t.Fatal("deleted included template in incomplete graph")
	}
	if err := put("leaf", "restored"); err != nil {
		t.Fatal(err)
	}
}
