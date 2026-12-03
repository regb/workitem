package coordinator

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/regb/workitem/internal/apperr"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

const maxSchedules = 200

// migrateSchedules rewrites the former prompt/settings records in the same
// transaction as startup. Revisions and firing bookkeeping do not change.
func migrateSchedules(tx *bolt.Tx) error {
	bucket := tx.Bucket(bucketSchedules)
	if bucket == nil {
		return nil
	}
	type replacement struct{ key, raw []byte }
	var replacements []replacement
	err := bucket.ForEach(func(key, raw []byte) error {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return fmt.Errorf("decode schedule %s: expected an object: %v", key, err)
		}
		if _, current := fields["template"]; current {
			var value model.Schedule
			if err := json.Unmarshal(raw, &value); err != nil {
				return fmt.Errorf("decode schedule %s: %w", key, err)
			}
			if err := value.Validate(); err != nil {
				return fmt.Errorf("invalid schedule %s: %w", key, err)
			}
			return nil
		}
		var legacy struct {
			Title         string            `json:"title"`
			Prompt        string            `json:"prompt"`
			AgentProfile  string            `json:"agent_profile"`
			AgentSettings map[string]string `json:"agent_settings"`
			Labels        []string          `json:"labels"`
		}
		if err := json.Unmarshal(raw, &legacy); err != nil {
			return fmt.Errorf("decode legacy schedule %s: %w", key, err)
		}
		if strings.TrimSpace(legacy.Prompt) == "" || len(legacy.Prompt) > 64<<10 || !utf8.ValidString(legacy.Prompt) || strings.TrimSpace(legacy.AgentProfile) == "" || len(legacy.Title) > 200 || strings.ContainsAny(legacy.Title, "\r\n") || !utf8.ValidString(legacy.Title) {
			return fmt.Errorf("invalid legacy schedule %s: invalid prompt, title or agent profile", key)
		}
		labels, err := model.NormalizeLabels(legacy.Labels)
		if err != nil {
			return fmt.Errorf("invalid legacy schedule %s: %w", key, err)
		}
		// JSON is valid YAML. Always emit frontmatter, so a legacy prompt
		// beginning with --- remains body text, not template settings.
		variables := map[string]string{}
		for setting := range legacy.AgentSettings {
			if setting != "model" && setting != "reasoning" {
				return fmt.Errorf("invalid legacy schedule %s: unknown agent setting %q", key, setting)
			}
		}
		metadata := map[string]any{"agent": legacy.AgentProfile, "title": migrateScheduleText(legacy.Title, variables), "labels": labels}
		for _, setting := range []string{"model", "reasoning"} {
			if value := legacy.AgentSettings[setting]; value != "" {
				name := "legacy_setting_" + setting
				variables[name] = value
				metadata[setting] = "{{" + name + "}}"
			}
		}
		header, err := json.Marshal(metadata)
		if err != nil {
			return err
		}
		use := model.PromptTemplateUse{Inline: "---\n" + string(header) + "\n---\n" + migrateScheduleText(legacy.Prompt, variables), Variables: variables}
		var value model.Schedule
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("decode schedule %s: %w", key, err)
		}
		value.Template = use
		if err := value.Validate(); err != nil {
			return fmt.Errorf("invalid migrated schedule %s: %w", key, err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		replacements = append(replacements, replacement{append([]byte(nil), key...), encoded})
		return nil
	})
	if err != nil {
		return err
	}
	for _, value := range replacements {
		if err := bucket.Put(value.key, value.raw); err != nil {
			return err
		}
	}
	return nil
}

var legacySchedulePlaceholder = regexp.MustCompile(`\{\{[^{}]*\}\}`)

func migrateScheduleText(value string, variables map[string]string) string {
	return legacySchedulePlaceholder.ReplaceAllStringFunc(value, func(token string) string {
		switch token {
		case "{{repo}}", "{{date}}", "{{time}}", "{{datetime}}", "{{weekday}}":
			return token
		}
		// The old renderer left unknown placeholders literal. A variable's
		// value is inserted once, so even template syntax stays literal.
		key := fmt.Sprintf("legacy_literal_%d", len(variables))
		variables[key] = token
		return "{{" + key + "}}"
	})
}

// ErrScheduleChanged means a schedule was edited since the caller read it.
var ErrScheduleChanged = apperr.Stalef("schedule changed since it was read; reload and try again")

func scheduleBucket(tx *bolt.Tx) (*bolt.Bucket, error) {
	if bucket := tx.Bucket(bucketSchedules); bucket != nil {
		return bucket, nil
	}
	if !tx.Writable() {
		return nil, nil
	}
	return tx.CreateBucketIfNotExists(bucketSchedules)
}

func readSchedule(bucket *bolt.Bucket, id string) (model.Schedule, bool, error) {
	var value model.Schedule
	raw := bucket.Get([]byte(id))
	if raw == nil {
		return value, false, nil
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return value, false, fmt.Errorf("decode schedule %s: %w", id, err)
	}
	return value, true, nil
}

func writeSchedule(bucket *bolt.Bucket, value model.Schedule) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return bucket.Put([]byte(value.ID), raw)
}

// ListSchedules returns every schedule, oldest first.
func (d *Database) ListSchedules() ([]model.Schedule, error) {
	out := []model.Schedule{}
	err := d.db.View(func(tx *bolt.Tx) error {
		bucket, err := scheduleBucket(tx)
		if err != nil || bucket == nil {
			return err
		}
		return bucket.ForEach(func(key, raw []byte) error {
			var value model.Schedule
			if err := json.Unmarshal(raw, &value); err != nil {
				return fmt.Errorf("decode schedule %s: %w", key, err)
			}
			out = append(out, value)
			return nil
		})
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, err
}

// Schedule reads one schedule.
func (d *Database) Schedule(id string) (model.Schedule, bool, error) {
	var value model.Schedule
	var found bool
	err := d.db.View(func(tx *bolt.Tx) error {
		bucket, err := scheduleBucket(tx)
		if err != nil || bucket == nil {
			return err
		}
		value, found, err = readSchedule(bucket, id)
		return err
	})
	return value, found, err
}

// PutSchedule creates a schedule (empty ID) or replaces the fields a person
// sets on an existing one. expectedRevision, when nonzero, fences an edit.
// Changing the schedule computes its next firing from now.
func (d *Database) PutSchedule(value model.Schedule, expectedRevision uint32, now time.Time) (model.Schedule, error) {
	if err := value.Validate(); err != nil {
		return model.Schedule{}, err
	}
	var result model.Schedule
	err := d.updateNotify(func(tx *bolt.Tx) error {
		bucket, err := scheduleBucket(tx)
		if err != nil {
			return err
		}
		if value.ID == "" {
			if bucket.Stats().KeyN >= maxSchedules {
				return fmt.Errorf("at most %d schedules", maxSchedules)
			}
			id, err := model.NewID()
			if err != nil {
				return err
			}
			value.ID, value.CreatedAt, value.Revision = id, now, 0
			value.LastRunAt, value.LastItemID, value.LastError, value.LastSkip, value.OpenRuns = nil, "", "", "", nil
		} else {
			current, found, err := readSchedule(bucket, value.ID)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("schedule %s not found", value.ID)
			}
			if expectedRevision != 0 && current.Revision != expectedRevision {
				return ErrScheduleChanged
			}
			value.CreatedAt, value.Revision = current.CreatedAt, current.Revision
			value.LastRunAt, value.LastItemID, value.LastError, value.LastSkip, value.OpenRuns = current.LastRunAt, current.LastItemID, current.LastError, current.LastSkip, current.OpenRuns
		}
		value.Revision++
		value.UpdatedAt = now
		value.NextRunAt = value.Next(now)
		result = value
		return writeSchedule(bucket, value)
	})
	return result, err
}

// DeleteSchedule removes a schedule. Items it started are unaffected.
func (d *Database) DeleteSchedule(id string) error {
	return d.updateNotify(func(tx *bolt.Tx) error {
		bucket, err := scheduleBucket(tx)
		if err != nil {
			return err
		}
		if _, found, err := readSchedule(bucket, id); err != nil {
			return err
		} else if !found {
			return fmt.Errorf("schedule %s not found", id)
		}
		return bucket.Delete([]byte(id))
	})
}

// AdvanceSchedule moves a schedule past the firing due at due, to its next
// firing after now. It reports false when another caller already advanced
// it, so each firing is taken once. It does not change the revision: it
// is bookkeeping, not an edit.
func (d *Database) AdvanceSchedule(id string, due, now time.Time) (model.Schedule, bool, error) {
	var result model.Schedule
	taken := false
	err := d.updateNotify(func(tx *bolt.Tx) error {
		bucket, err := scheduleBucket(tx)
		if err != nil {
			return err
		}
		current, found, err := readSchedule(bucket, id)
		if err != nil || !found || current.NextRunAt == nil || !current.NextRunAt.Equal(due) {
			result = current
			return err
		}
		current.NextRunAt = current.Next(now)
		// A one-off is done once taken: it stays, disabled, with its run.
		if current.Once() {
			current.Enabled, current.NextRunAt = false, nil
		}
		result, taken = current, true
		return writeSchedule(bucket, current)
	})
	return result, taken, err
}

// RecordScheduleRun records the outcome of a firing.
func (d *Database) RecordScheduleRun(id string, at time.Time, itemID, failure string) error {
	return d.updateNotify(func(tx *bolt.Tx) error {
		bucket, err := scheduleBucket(tx)
		if err != nil {
			return err
		}
		current, found, err := readSchedule(bucket, id)
		if err != nil || !found {
			return err
		}
		at = at.UTC()
		current.LastRunAt, current.LastItemID, current.LastError, current.LastSkip = &at, itemID, failure, ""
		current.AddOpenRun(itemID)
		return writeSchedule(bucket, current)
	})
}

// RecordScheduleSkip records a firing that started nothing because runs were
// still open, forgetting the runs found closed.
func (d *Database) RecordScheduleSkip(id string, at time.Time, reason string, closed []string) error {
	return d.updateSchedule(id, func(current *model.Schedule) {
		at = at.UTC()
		current.LastRunAt, current.LastItemID, current.LastError, current.LastSkip = &at, "", "", reason
		current.ForgetRuns(closed)
	})
}

// ForgetScheduleRuns drops runs found closed from the schedule's open runs.
// Runs recorded meanwhile stay.
func (d *Database) ForgetScheduleRuns(id string, closed []string) error {
	if len(closed) == 0 {
		return nil
	}
	return d.updateSchedule(id, func(current *model.Schedule) { current.ForgetRuns(closed) })
}

func (d *Database) updateSchedule(id string, change func(*model.Schedule)) error {
	return d.updateNotify(func(tx *bolt.Tx) error {
		bucket, err := scheduleBucket(tx)
		if err != nil {
			return err
		}
		current, found, err := readSchedule(bucket, id)
		if err != nil || !found {
			return err
		}
		change(&current)
		return writeSchedule(bucket, current)
	})
}

// RecordScheduleOutcome records why a run's start failed, unless a later run
// has been recorded since.
func (d *Database) RecordScheduleOutcome(id, itemID, failure string) error {
	return d.updateNotify(func(tx *bolt.Tx) error {
		bucket, err := scheduleBucket(tx)
		if err != nil {
			return err
		}
		current, found, err := readSchedule(bucket, id)
		if err != nil || !found || current.LastItemID != itemID {
			return err
		}
		current.LastError = failure
		return writeSchedule(bucket, current)
	})
}
