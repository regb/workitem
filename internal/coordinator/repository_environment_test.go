package coordinator

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestRepositoryEnvironmentKeepsValuesOutOfHistory(t *testing.T) {
	db := registeredDatabase(t, "project")
	empty, err := db.RepositoryEnvironment("project")
	if err != nil || empty.Environment.Revision != 0 || len(empty.Environment.Vars) != 0 {
		t.Fatal(empty, err)
	}
	secret := "sk-very-secret"
	set, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: "project", Set: []model.EnvVar{{Key: "API_KEY", Value: secret}, {Key: "PORT", Value: "8080"}}})
	if err != nil || set.Environment.Revision != 1 {
		t.Fatal(set, err)
	}
	unset, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: importTestID, Set: []model.EnvVar{{Key: "PORT", Value: "9090"}}, Unset: []string{"API_KEY"}})
	if err != nil || unset.Environment.Revision != 2 || !reflect.DeepEqual(unset.Environment.Vars, []model.EnvVar{{Key: "PORT", Value: "9090"}}) {
		t.Fatal(unset, err)
	}
	// A save from an older read is refused; one from the current read wins.
	stale := uint64(1)
	if _, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: "project", ExpectedRevision: &stale, Replace: true}); err == nil {
		t.Fatal("stale replace accepted")
	}
	current := uint64(2)
	replaced, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: "project", ExpectedRevision: &current, Replace: true, Set: []model.EnvVar{{Key: "A", Value: "1"}}})
	if err != nil || replaced.Environment.Revision != 3 || len(replaced.Environment.Vars) != 1 {
		t.Fatal(replaced, err)
	}
	same, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: "project", Set: []model.EnvVar{{Key: "A", Value: "1"}}})
	if err != nil || same.Environment.Revision != 3 {
		t.Fatal("an unchanged set bumped the revision", same, err)
	}
	// A variable may refer to a stored secret by name.
	ref, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: "project", Set: []model.EnvVar{{Key: "GH_TOKEN", Secret: "github"}}})
	if err != nil || ref.Environment.Revision != 4 || !reflect.DeepEqual(ref.Environment.Vars, []model.EnvVar{{Key: "A", Value: "1"}, {Key: "GH_TOKEN", Secret: "github"}}) {
		t.Fatal(ref, err)
	}
	read, err := db.RepositoryEnvironment("project")
	if err != nil || !reflect.DeepEqual(read.Environment.Vars, ref.Environment.Vars) {
		t.Fatal(read, err)
	}
	// A replacement that lists it by key alone, as a client that edits only
	// values does, keeps the reference; one that gives a value replaces it.
	revision := uint64(4)
	kept, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: "project", ExpectedRevision: &revision, Replace: true, Set: []model.EnvVar{{Key: "A", Value: "2"}, {Key: "GH_TOKEN"}}})
	if err != nil || !reflect.DeepEqual(kept.Environment.Vars, []model.EnvVar{{Key: "A", Value: "2"}, {Key: "GH_TOKEN", Secret: "github"}}) {
		t.Fatal(kept, err)
	}
	if _, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: "project", Set: []model.EnvVar{{Key: "A", Value: "1"}}}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]model.EnvVar{{{Key: "B", Value: "v", Secret: "github"}}, {{Key: "B", Secret: "../escape"}}, {{Key: "1A"}}, {{Key: "WI_ID"}}, {{Key: "TMUX"}}, {{Key: "A"}, {Key: "A"}}} {
		if _, err := db.SetRepositoryEnvironment(SetRepositoryEnvironmentCommand{Selector: "project", Set: bad}); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	events := 0
	if err := db.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketEvents).ForEach(func(_, value []byte) error {
			if bytes.Contains(value, []byte(secret)) || bytes.Contains(value, []byte("9090")) {
				t.Fatal("a value entered history")
			}
			if bytes.Contains(value, []byte("repository.environment_changed")) {
				events++
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if events != 6 {
		t.Fatalf("events = %d", events)
	}
}

// A named environment stored when environments could ask for a least
// isolation still reads, and changes, with that setting dropped.
func TestEnvironmentStoredWithIsolationStillReads(t *testing.T) {
	db := registeredDatabase(t, "project")
	created, err := db.PutEnvironmentSettings(PutEnvironmentSettingsCommand{Selector: "project", Name: "prod", Create: true})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Repository.ID
	stored := []byte(`{"repository_id":"` + id + `","name":"prod","min_isolation":"container","revision":1,"vars":[{"key":"A","value":"1"}]}`)
	if err := db.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketProjections).Bucket([]byte(RepositoryEnvironmentProjection)).Put(environmentKey(id, "prod"), stored)
	}); err != nil {
		t.Fatal(err)
	}
	read, err := db.NamedEnvironment("project", "prod")
	if err != nil || read.Environment.Revision != 1 || !reflect.DeepEqual(read.Environment.Vars, []model.EnvVar{{Key: "A", Value: "1"}}) {
		t.Fatal(read, err)
	}
	listed, err := db.ListEnvironments("project")
	if err != nil {
		t.Fatal(listed, err)
	}
	description := "production"
	changed, err := db.PutEnvironmentSettings(PutEnvironmentSettingsCommand{Selector: "project", Name: "prod", Description: &description})
	if err != nil || changed.Environment.Revision != 2 || changed.Environment.Description != description {
		t.Fatal(changed, err)
	}
	if err := db.db.View(func(tx *bolt.Tx) error {
		if raw := tx.Bucket(bucketProjections).Bucket([]byte(RepositoryEnvironmentProjection)).Get(environmentKey(id, "prod")); bytes.Contains(raw, []byte("isolation")) {
			t.Fatalf("rewritten with isolation: %s", raw)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
