package coordinator

import (
	"sync"
	"testing"

	"github.com/regb/workitem/internal/model"
)

func TestPromptTemplatesShadowFenceAndDelete(t *testing.T) {
	db, _ := itemDatabase(t)
	repo := "01M4RGTJXPRJCEVN3TZVE18W5X"
	put := func(scope, body string, expected uint32) model.PromptTemplate {
		t.Helper()
		out, err := db.PutPromptTemplate(model.PromptTemplate{Name: "review", RepositoryID: scope, Content: body}, expected)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	global := put("", "global", 0)
	local := put(repo, "repository", 0)
	if global.Revision != 1 || local.Revision != 1 {
		t.Fatal(global, local)
	}
	all, err := db.ListPromptTemplates(repo)
	if err != nil || len(all) != 1 || all[0].Content != "repository" {
		t.Fatal(all, err)
	}
	all, err = db.ListPromptTemplates("")
	if err != nil || len(all) != 1 || all[0].Content != "global" {
		t.Fatal(all, err)
	}
	local = put(repo, "updated", 1)
	if local.Revision != 2 {
		t.Fatal(local)
	}
	if _, err := db.PutPromptTemplate(local, 1); err == nil {
		t.Fatal("stale write accepted")
	}
	if err := db.DeletePromptTemplate(repo, "review", 1); err == nil {
		t.Fatal("stale deletion accepted")
	}
	if err := db.DeletePromptTemplate(repo, "review", 2); err != nil {
		t.Fatal(err)
	}
	got, found, err := db.PromptTemplate(repo, "review", false)
	if err != nil || !found || got.Content != "global" {
		t.Fatal(got, found, err)
	}
	_, found, err = db.PromptTemplate(repo, "review", true)
	if err != nil || found {
		t.Fatal(found, err)
	}
	if _, err := db.PutPromptTemplate(model.PromptTemplate{Name: "../escape", Content: "body"}, 0); err == nil {
		t.Fatal("invalid name accepted")
	}
}

func TestPromptTemplatesPersistAcrossReopen(t *testing.T) {
	db, root := itemDatabase(t)
	if _, err := db.PutPromptTemplate(model.PromptTemplate{Name: "saved", Content: "body"}, 0); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, found, err := reopened.PromptTemplate("", "saved", true)
	if err != nil || !found || got.Content != "body" || got.Revision != 1 {
		t.Fatal(got, found, err)
	}
}

func TestPromptTemplateConcurrentEditsFence(t *testing.T) {
	db, _ := itemDatabase(t)
	value, err := db.PutPromptTemplate(model.PromptTemplate{Name: "test", Content: "body"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := db.PutPromptTemplate(value, 1); results <- err }()
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("successful fenced edits: %d", success)
	}
}
