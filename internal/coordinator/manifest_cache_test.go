package coordinator

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/version"
	bolt "go.etcd.io/bbolt"
)

// setTitle stores a new title for an item as any writer may: straight into
// the projection.
func setTitle(tx *bolt.Tx, id, title string) error {
	var manifest model.Manifest
	if _, err := readProjectionTx(tx, ManifestProjection, id, &manifest); err != nil {
		return err
	}
	manifest.Title = title
	return putProjectionValue(tx, ManifestProjection, id, manifest)
}

func TestListedManifestsFollowEveryCommit(t *testing.T) {
	now := time.Now().UTC()
	ids := []string{importTestID, mustID(t), mustID(t)}
	repository := mustID(t)
	db, _ := itemDatabase(t)
	if _, err := db.RegisterRepository(repositoryTestCommand(repository, "before")); err != nil {
		t.Fatal(err)
	}
	var items []model.Manifest
	for i, id := range ids {
		m := testManifest(id, fmt.Sprintf("item-%d", i), "first", now)
		m.Repository = model.Repository{ID: repository}
		items = append(items, m)
	}
	importItems(t, db, items...)
	// check compares both reads with the stored records, decoded afresh.
	check := func(step string, count int) map[string]model.Manifest {
		t.Helper()
		listed, err := db.ListManifests()
		if err != nil || len(listed) != count {
			t.Fatalf("%s: listed %d items, want %d: %v", step, len(listed), count, err)
		}
		byID := map[string]model.Manifest{}
		for i, m := range listed {
			if i > 0 && listed[i-1].ID >= m.ID {
				t.Fatalf("%s: not in ID order", step)
			}
			var stored model.Manifest
			if _, err := db.ReadProjection(ManifestProjection, m.ID, &stored); err != nil {
				t.Fatal(err)
			}
			if err := db.resolveRepository(&stored.Repository); err != nil {
				t.Fatal(err)
			}
			one, err := db.CanonicalManifest(m.ID)
			if err != nil || !reflect.DeepEqual(m, stored) || !reflect.DeepEqual(one.Manifest, stored) {
				t.Fatalf("%s: listed\n%+v\nread\n%+v\nstored\n%+v %v", step, m, one.Manifest, stored, err)
			}
			byID[m.ID] = m
		}
		return byID
	}
	check("import", 3)
	if err := db.db.Update(func(tx *bolt.Tx) error { return setTitle(tx, ids[1], "second") }); err != nil {
		t.Fatal(err)
	}
	if got := check("change", 3)[ids[1]].Title; got != "second" {
		t.Fatalf("title %q", got)
	}
	rename := renameTestCommand("rename", "before", "after")
	rename.RepositoryID = repository
	if _, err := db.RenameRepository(rename); err != nil {
		t.Fatal(err)
	}
	if one, err := db.CanonicalManifest(ids[0]); err != nil || one.Manifest.Repository.Name != "after" {
		t.Fatalf("one item after its repository's rename: %+v %v", one.Manifest.Repository, err)
	}
	for id, m := range check("rename", 3) {
		if m.Repository.Name != "after" {
			t.Fatalf("%s shows repository %q", id, m.Repository.Name)
		}
	}
	// A transaction sees its own changes; rolled back, nobody else does.
	rollback := errors.New("roll back")
	err := db.db.Update(func(tx *bolt.Tx) error {
		if err := setTitle(tx, ids[2], "never"); err != nil {
			return err
		}
		inside, err := db.manifestsTx(tx, func(m *model.Manifest) bool { return m.Title == "never" })
		if err != nil || len(inside) != 1 {
			t.Errorf("the transaction does not see its change: %+v %v", inside, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if got := check("rollback", 3)[ids[2]].Title; got != "first" {
		t.Fatalf("title %q", got)
	}
	importItems(t, db, items[1:]...)
	check("removal", 2)
}

// A reader that starts after a commit returned sees it, whatever other
// readers and writers do.
func TestListedManifestsAreNeverOlderThanACommit(t *testing.T) {
	now := time.Now().UTC()
	ids := []string{mustID(t), mustID(t), mustID(t), mustID(t)}
	db, _ := itemDatabase(t, testItems(now, ids...)...)
	var wait sync.WaitGroup
	for _, id := range ids {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for n := range 50 {
				title := fmt.Sprint(n)
				if err := db.db.Update(func(tx *bolt.Tx) error { return setTitle(tx, id, title) }); err != nil {
					t.Error(err)
					return
				}
				listed, err := db.ListManifests()
				if err != nil {
					t.Error(err)
					return
				}
				for _, m := range listed {
					if m.ID == id && m.Title != title {
						t.Errorf("listed title %s after storing %s", m.Title, title)
					}
				}
			}
		}()
	}
	wait.Wait()
}

func TestCallersMayChangeListedManifests(t *testing.T) {
	m := testManifest(importTestID, "item", "title", time.Now().UTC())
	m.Labels = []string{"one"}
	m.AgentSettings = map[string]string{"model": "one"}
	m.Checkout.Claim = &model.WorkspaceClaim{ID: "claim", Path: "/one"}
	db, _ := itemDatabase(t, m)
	server := &Server{database: db, buildIdentity: version.BuildIdentity()}
	client := server.LocalClient()
	reads := map[string]func() model.Manifest{
		"list": func() model.Manifest {
			all, err := db.ListManifests()
			if err != nil {
				t.Fatal(err)
			}
			return all[0]
		},
		"one": func() model.Manifest {
			one, err := db.CanonicalManifest(importTestID)
			if err != nil {
				t.Fatal(err)
			}
			return one.Manifest
		},
		"client list": func() model.Manifest {
			all, err := client.ListManifests(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return all[0]
		},
		"client one": func() model.Manifest {
			one, err := client.CanonicalManifest(t.Context(), importTestID)
			if err != nil {
				t.Fatal(err)
			}
			return one.Manifest
		},
	}
	want, _ := json.Marshal(reads["list"]())
	for name, read := range reads {
		got := read()
		got.Labels[0], got.AgentSettings["model"], got.Checkout.Claim.Path = "changed", "changed", "changed"
		for other, again := range reads {
			if now, _ := json.Marshal(again()); string(now) != string(want) {
				t.Errorf("a change to what %s returned shows in %s: %s", name, other, now)
			}
		}
	}
}
