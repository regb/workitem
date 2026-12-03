package coordinator

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

func seedScheduleRecords(t *testing.T, db *Database, records map[string][]byte) {
	t.Helper()
	if err := db.db.Update(func(tx *bolt.Tx) error {
		for key, raw := range records {
			if err := tx.Bucket(bucketSchedules).Put([]byte(key), raw); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func scheduleRecord(t *testing.T, db *Database, id string) []byte {
	t.Helper()
	var raw []byte
	if err := db.db.View(func(tx *bolt.Tx) error { raw = bytes.Clone(tx.Bucket(bucketSchedules).Get([]byte(id))); return nil }); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestLegacySchedulesMigrateOnOpenWithoutChangingRuns(t *testing.T) {
	db, root := itemDatabase(t)
	due := time.Date(2030, 1, 2, 9, 0, 0, 0, time.UTC)
	prompt := "---\nnot: metadata\n---\n{{repo}} {{date}} {{time}} {{datetime}} {{weekday}} {{unknown}} {{ date }}"
	legacy := map[string]any{
		"id": "legacy", "revision": 7, "repository_id": "r", "cron": "0 9 * * *", "time_zone": "Europe/Paris",
		"title": "Triage {{repo}} {{unknown}}", "prompt": prompt, "agent_profile": "test", "agent_settings": map[string]string{"model": "vendor/model", "reasoning": "high"}, "labels": []string{"ci", "nightly"},
		"enabled": true, "max_open": 2, "created_at": due.Add(-time.Hour), "updated_at": due,
		"next_run_at": due, "last_run_at": due.Add(-24 * time.Hour), "last_item_id": "old", "last_error": "failed", "last_skip": "skipped", "open_runs": []string{"old"},
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	seedScheduleRecords(t, db, map[string][]byte{"legacy": raw})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	value, found, err := db.Schedule("legacy")
	if err != nil || !found {
		t.Fatalf("read: %v %v", found, err)
	}
	if value.Revision != 7 || value.NextRunAt == nil || !value.NextRunAt.Equal(due) || value.LastItemID != "old" || value.LastError != "failed" || value.LastSkip != "skipped" || !reflect.DeepEqual(value.OpenRuns, []string{"old"}) || value.MaxOpen != 2 {
		t.Fatalf("bookkeeping changed: %+v", value)
	}
	location, err := value.Location()
	if err != nil {
		t.Fatal(err)
	}
	vars := model.PromptTemplateVariables("test-repo", due.In(location))
	for key, val := range value.Template.Variables {
		vars[key] = val
	}
	rendered, err := model.RenderPromptTemplate(value.Template.Inline, vars)
	if err != nil {
		t.Fatal(err)
	}
	if rendered.Body != model.RenderScheduleText(prompt, due, location, "test-repo") || rendered.Title != "Triage test-repo {{unknown}}" || rendered.AgentProfile != "test" || !reflect.DeepEqual(rendered.AgentSettings, map[string]string{"model": "vendor/model", "reasoning": "high"}) || !reflect.DeepEqual(rendered.Labels, []string{"ci", "nightly"}) {
		t.Fatalf("behavior changed: %+v", rendered)
	}
	migrated := scheduleRecord(t, db, "legacy")
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(migrated, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"prompt", "title", "agent_profile", "agent_settings", "labels"} {
		if _, exists := fields[key]; exists {
			t.Errorf("legacy field retained: %s", key)
		}
	}
	if err := db.initialize(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(migrated, scheduleRecord(t, db, "legacy")) {
		t.Fatal("second migration changed record")
	}
}

func TestLegacyOneOffScheduleMigration(t *testing.T) {
	db, _ := itemDatabase(t)
	raw := []byte(`{"id":"once","repository_id":"r","run_at":"2030-01-02T09:00:00Z","prompt":"remind me","agent_profile":"test","enabled":false,"revision":3}`)
	seedScheduleRecords(t, db, map[string][]byte{"once": raw})
	if err := db.initialize(); err != nil {
		t.Fatal(err)
	}
	value, _, err := db.Schedule("once")
	if err != nil {
		t.Fatal(err)
	}
	if !value.Once() || value.Enabled || value.Revision != 3 || value.Template.Name != "" || !strings.HasSuffix(value.Template.Inline, "remind me") {
		t.Fatalf("one-off changed: %+v", value)
	}
}

func TestScheduleMigrationRejectsMalformedRecordsAtomically(t *testing.T) {
	for name, bad := range map[string]string{
		"invalid JSON": `{`, "null": `null`, "array": `[]`, "wrong field type": `{"prompt":42}`,
		"missing prompt":  `{"repository_id":"r","cron":"@daily","agent_profile":"test"}`,
		"invalid cron":    `{"repository_id":"r","cron":"bad","prompt":"p","agent_profile":"test"}`,
		"unknown setting": `{"repository_id":"r","cron":"@daily","prompt":"p","agent_profile":"test","agent_settings":{"unknown":"x"}}`,
		"invalid labels":  `{"repository_id":"r","cron":"@daily","prompt":"p","agent_profile":"test","labels":["semi;colon"]}`,
		"null template":   `{"repository_id":"r","cron":"@daily","template":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			db, _ := itemDatabase(t)
			good := []byte(`{"id":"a","repository_id":"r","cron":"@daily","prompt":"p","agent_profile":"test"}`)
			seedScheduleRecords(t, db, map[string][]byte{"a": good, "z": []byte(bad)})
			if err := db.initialize(); err == nil || !strings.Contains(err.Error(), "schedule") {
				t.Fatalf("malformed record accepted: %v", err)
			}
			if !bytes.Equal(good, scheduleRecord(t, db, "a")) {
				t.Fatal("failed migration partially rewrote records")
			}
		})
	}
}
