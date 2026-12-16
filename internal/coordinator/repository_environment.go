package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/regb/workitem/internal/apperr"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

const (
	RepositoryEnvironmentProjection = "repository_environment"
	MethodRepositoryEnvironment     = "repository_environment"
	MethodSetRepositoryEnvironment  = "repository_environment_set"
	MethodListEnvironments          = "repository_environment_list"
	MethodPutEnvironmentSettings    = "repository_environment_put"
	MethodDeleteEnvironment         = "repository_environment_delete"
	maxNamedEnvironments            = 100
	maxRepositoryEnvironmentBytes   = 256 << 10
	maxRepositoryEnvironmentVars    = 500
)

type RepositoryEnvironmentRequest struct {
	Selector string `json:"selector"`
	// Environment names a named environment; empty reads the default.
	Environment string `json:"environment,omitempty"`
}

type RepositoryEnvironmentResult struct {
	Repository  model.OwnedRepository       `json:"repository"`
	Environment model.RepositoryEnvironment `json:"environment"`
}

// SetRepositoryEnvironmentCommand changes a repository's variables: with
// Replace, Set becomes the whole list; otherwise Set adds or updates and
// Unset removes. ExpectedRevision, when given, fences a stale change.
type SetRepositoryEnvironmentCommand struct {
	Selector string `json:"selector"`
	// Environment names a named environment, which must exist; empty
	// changes the repository's default environment.
	Environment      string         `json:"environment,omitempty"`
	ExpectedRevision *uint64        `json:"expected_revision,omitempty"`
	Replace          bool           `json:"replace,omitempty"`
	Set              []model.EnvVar `json:"set,omitempty"`
	Unset            []string       `json:"unset,omitempty"`
}

// PutEnvironmentSettingsCommand creates a named environment, or changes its
// description, isolation requirement and hosts; a nil field is unchanged.
type PutEnvironmentSettingsCommand struct {
	Selector         string    `json:"selector"`
	Name             string    `json:"name"`
	Create           bool      `json:"create,omitempty"`
	ExpectedRevision *uint64   `json:"expected_revision,omitempty"`
	Description      *string   `json:"description,omitempty"`
	MinIsolation     *string   `json:"min_isolation,omitempty"`
	Hosts            *[]string `json:"hosts,omitempty"`
}

// DeleteEnvironmentCommand deletes a named environment. Callers refuse first
// when open items name it.
type DeleteEnvironmentCommand struct {
	Selector string `json:"selector"`
	Name     string `json:"name"`
}

// ListEnvironmentsResult is a repository's default environment, then its
// named ones by name.
type ListEnvironmentsResult struct {
	Repository   model.OwnedRepository         `json:"repository"`
	Environments []model.RepositoryEnvironment `json:"environments"`
}

func (c *Client) RepositoryEnvironment(ctx context.Context, selector string) (RepositoryEnvironmentResult, error) {
	return c.NamedEnvironment(ctx, selector, "")
}

// NamedEnvironment reads one environment of a repository; an empty name
// reads its default environment.
func (c *Client) NamedEnvironment(ctx context.Context, selector, name string) (RepositoryEnvironmentResult, error) {
	var result RepositoryEnvironmentResult
	err := c.Call(ctx, MethodRepositoryEnvironment, RepositoryEnvironmentRequest{Selector: selector, Environment: name}, &result)
	return result, err
}

func (c *Client) SetRepositoryEnvironment(ctx context.Context, command SetRepositoryEnvironmentCommand) (RepositoryEnvironmentResult, error) {
	var result RepositoryEnvironmentResult
	err := c.Call(ctx, MethodSetRepositoryEnvironment, command, &result)
	return result, err
}

func (c *Client) ListEnvironments(ctx context.Context, selector string) (ListEnvironmentsResult, error) {
	var result ListEnvironmentsResult
	err := c.Call(ctx, MethodListEnvironments, RepositoryEnvironmentRequest{Selector: selector}, &result)
	return result, err
}

func (c *Client) PutEnvironmentSettings(ctx context.Context, command PutEnvironmentSettingsCommand) (RepositoryEnvironmentResult, error) {
	var result RepositoryEnvironmentResult
	err := c.Call(ctx, MethodPutEnvironmentSettings, command, &result)
	return result, err
}

func (c *Client) DeleteEnvironment(ctx context.Context, command DeleteEnvironmentCommand) error {
	return c.Call(ctx, MethodDeleteEnvironment, command, nil)
}

// environmentKey is where an environment is stored: the repository's ID for
// its default environment, the ID and the name for a named one.
func environmentKey(id, name string) []byte {
	if name == "" {
		return []byte(id)
	}
	return []byte(id + "/" + name)
}

// readEnvironmentTx reads an environment. A missing default environment is
// an empty one; a missing named one is reported as not found.
func readEnvironmentTx(tx *bolt.Tx, id, name string) (model.RepositoryEnvironment, error) {
	record := model.RepositoryEnvironment{RepositoryID: id, Name: name, Vars: []model.EnvVar{}}
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(RepositoryEnvironmentProjection))
	var raw []byte
	if bucket != nil {
		raw = bucket.Get(environmentKey(id, name))
	}
	if raw == nil {
		if name != "" {
			return record, apperr.NotFoundf("environment %q not found", name)
		}
		return record, nil
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return record, fmt.Errorf("decode repository environment: %w", err)
	}
	if record.RepositoryID != id || record.Name != name {
		return record, fmt.Errorf("repository environment identity mismatch")
	}
	if record.Vars == nil {
		record.Vars = []model.EnvVar{}
	}
	return record, nil
}

// RepositoryEnvironment reads a repository's variables, by name or ID.
func (d *Database) RepositoryEnvironment(selector string) (RepositoryEnvironmentResult, error) {
	settings, err := d.RepositorySettings(selector)
	if err != nil {
		return RepositoryEnvironmentResult{}, err
	}
	result := RepositoryEnvironmentResult{Repository: settings.Repository}
	err = d.db.View(func(tx *bolt.Tx) error {
		result.Environment, err = readEnvironmentTx(tx, settings.Repository.ID, "")
		return err
	})
	return result, err
}

// NamedEnvironment reads one environment of a repository, by its name; an
// empty name reads the default.
func (d *Database) NamedEnvironment(selector, name string) (RepositoryEnvironmentResult, error) {
	settings, err := d.RepositorySettings(selector)
	if err != nil {
		return RepositoryEnvironmentResult{}, err
	}
	result := RepositoryEnvironmentResult{Repository: settings.Repository}
	err = d.db.View(func(tx *bolt.Tx) error {
		result.Environment, err = readEnvironmentTx(tx, settings.Repository.ID, name)
		return err
	})
	return result, err
}

// ListEnvironments reads a repository's default environment and its named
// ones, by name.
func (d *Database) ListEnvironments(selector string) (ListEnvironmentsResult, error) {
	settings, err := d.RepositorySettings(selector)
	if err != nil {
		return ListEnvironmentsResult{}, err
	}
	id := settings.Repository.ID
	result := ListEnvironmentsResult{Repository: settings.Repository}
	err = d.db.View(func(tx *bolt.Tx) error {
		value, err := readEnvironmentTx(tx, id, "")
		if err != nil {
			return err
		}
		result.Environments = append(result.Environments, value)
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(RepositoryEnvironmentProjection))
		if bucket == nil {
			return nil
		}
		prefix := []byte(id + "/")
		cursor := bucket.Cursor()
		for key, raw := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, raw = cursor.Next() {
			var record model.RepositoryEnvironment
			if err := json.Unmarshal(raw, &record); err != nil {
				return fmt.Errorf("decode repository environment: %w", err)
			}
			if record.Vars == nil {
				record.Vars = []model.EnvVar{}
			}
			result.Environments = append(result.Environments, record)
		}
		return nil
	})
	return result, err
}

func putEnvironmentTx(tx *bolt.Tx, environment model.RepositoryEnvironment) error {
	data, err := json.Marshal(environment)
	if err != nil {
		return err
	}
	if len(data) > maxRepositoryEnvironmentBytes {
		return fmt.Errorf("repository environment exceeds 256 KiB")
	}
	bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(RepositoryEnvironmentProjection))
	if err != nil {
		return err
	}
	return bucket.Put(environmentKey(environment.RepositoryID, environment.Name), data)
}

// PutEnvironmentSettings creates a named environment or changes its
// settings, recording the change without values.
func (d *Database) PutEnvironmentSettings(command PutEnvironmentSettingsCommand) (RepositoryEnvironmentResult, error) {
	if !model.ValidEnvironmentName(command.Name) {
		return RepositoryEnvironmentResult{}, apperr.Invalidf("environment name must start with a lowercase letter and contain only lowercase letters, digits and '-' (and not be %q)", model.DefaultEnvironment)
	}
	settings, err := d.RepositorySettings(command.Selector)
	if err != nil {
		return RepositoryEnvironmentResult{}, err
	}
	id := settings.Repository.ID
	result := RepositoryEnvironmentResult{Repository: settings.Repository}
	err = d.updateNotify(func(tx *bolt.Tx) error {
		environment, err := readEnvironmentTx(tx, id, command.Name)
		switch {
		case command.Create && err == nil:
			return apperr.Stalef("environment %q already exists in %s", command.Name, settings.Repository.Name)
		case command.Create && apperr.KindOf(err) == "not_found":
			if n, err := countNamedEnvironmentsTx(tx, id); err != nil {
				return err
			} else if n >= maxNamedEnvironments {
				return fmt.Errorf("a repository holds at most %d environments", maxNamedEnvironments)
			}
		case err != nil:
			return err
		}
		if command.ExpectedRevision != nil && *command.ExpectedRevision != environment.Revision {
			return apperr.Stalef("environment %q of %s changed since it was read; reload and try again", command.Name, settings.Repository.Name)
		}
		if command.Description != nil {
			environment.Description = strings.TrimSpace(*command.Description)
		}
		if command.MinIsolation != nil {
			environment.MinIsolation = *command.MinIsolation
		}
		if command.Hosts != nil {
			environment.Hosts = slices.Compact(slices.Sorted(slices.Values(*command.Hosts)))
		}
		if err := environment.ValidateSettings(); err != nil {
			return apperr.Invalidf("%s", err.Error())
		}
		environment.Revision++
		now := time.Now().UTC()
		environment.ChangedAt = &now
		if err := putEnvironmentTx(tx, environment); err != nil {
			return err
		}
		result.Environment = environment
		kind := "repository.environment_changed"
		if command.Create {
			kind = "repository.environment_created"
		}
		payload, _ := json.Marshal(map[string]any{"repository_id": id, "environment": command.Name, "revision": environment.Revision})
		_, err = appendDomainEventTx(tx, DomainEvent{ID: fmt.Sprintf("repository-environment-%s-%s-%d", id, command.Name, environment.Revision), Type: kind, Timestamp: now, Actor: model.OperatorUser, Payload: payload})
		return err
	})
	return result, err
}

// DeleteEnvironment deletes a named environment.
func (d *Database) DeleteEnvironment(command DeleteEnvironmentCommand) error {
	if !model.ValidEnvironmentName(command.Name) {
		return apperr.Invalidf("the default environment cannot be deleted; name a named environment")
	}
	settings, err := d.RepositorySettings(command.Selector)
	if err != nil {
		return err
	}
	id := settings.Repository.ID
	return d.updateNotify(func(tx *bolt.Tx) error {
		environment, err := readEnvironmentTx(tx, id, command.Name)
		if err != nil {
			return err
		}
		if err := tx.Bucket(bucketProjections).Bucket([]byte(RepositoryEnvironmentProjection)).Delete(environmentKey(id, command.Name)); err != nil {
			return err
		}
		now := time.Now().UTC()
		payload, _ := json.Marshal(map[string]any{"repository_id": id, "environment": command.Name, "revision": environment.Revision})
		_, err = appendDomainEventTx(tx, DomainEvent{ID: fmt.Sprintf("repository-environment-%s-%s-deleted-%d", id, command.Name, now.UnixNano()), Type: "repository.environment_deleted", Timestamp: now, Actor: model.OperatorUser, Payload: payload})
		return err
	})
}

func countNamedEnvironmentsTx(tx *bolt.Tx, id string) (int, error) {
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(RepositoryEnvironmentProjection))
	if bucket == nil {
		return 0, nil
	}
	n := 0
	prefix := []byte(id + "/")
	cursor := bucket.Cursor()
	for key, _ := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, _ = cursor.Next() {
		n++
	}
	return n, nil
}

// keepSecretRefs is the replacement list set, where an entry that names a
// variable referring to a stored secret with neither a value nor a secret
// keeps the reference: a client that edits only values (an older wi web)
// sends such a variable back as it read it, without its reference.
func keepSecretRefs(current, set []model.EnvVar) []model.EnvVar {
	refs := model.SecretRefs(current)
	if len(refs) == 0 {
		return set
	}
	next := make([]model.EnvVar, len(set))
	for i, v := range set {
		if secret := refs[v.Key]; secret != "" && v.Value == "" && v.Secret == "" {
			v.Secret = secret
		}
		next[i] = v
	}
	return next
}

// SetRepositoryEnvironment applies a change and records that the variables
// changed, naming keys but never values, which may be secrets.
func (d *Database) SetRepositoryEnvironment(command SetRepositoryEnvironmentCommand) (RepositoryEnvironmentResult, error) {
	if err := model.ValidEnv(command.Set); err != nil {
		return RepositoryEnvironmentResult{}, err
	}
	for _, key := range command.Unset {
		if err := model.ValidEnvKey(key); err != nil {
			return RepositoryEnvironmentResult{}, err
		}
	}
	settings, err := d.RepositorySettings(command.Selector)
	if err != nil {
		return RepositoryEnvironmentResult{}, err
	}
	id := settings.Repository.ID
	result := RepositoryEnvironmentResult{Repository: settings.Repository}
	err = d.updateNotify(func(tx *bolt.Tx) error {
		environment, err := readEnvironmentTx(tx, id, command.Environment)
		if err != nil {
			return err
		}
		if command.ExpectedRevision != nil && *command.ExpectedRevision != environment.Revision {
			return apperr.Stalef("the environment of %s changed since it was read; reload and try again", settings.Repository.Name)
		}
		next := environment.Vars
		if command.Replace {
			next = keepSecretRefs(environment.Vars, command.Set)
		} else {
			next = model.MergeEnv(next, command.Set, command.Unset)
		}
		if len(next) > maxRepositoryEnvironmentVars {
			return fmt.Errorf("a repository holds at most %d variables", maxRepositoryEnvironmentVars)
		}
		changed := model.EnvChanges(environment.Vars, next)
		environment.Vars = append([]model.EnvVar{}, next...)
		result.Environment = environment
		if len(changed) == 0 {
			return nil
		}
		environment.Revision++
		now := time.Now().UTC()
		environment.ChangedAt = &now
		if err := putEnvironmentTx(tx, environment); err != nil {
			return err
		}
		result.Environment = environment
		payload, _ := json.Marshal(map[string]any{"repository_id": id, "environment": command.Environment, "keys": changed, "revision": environment.Revision})
		eventID := fmt.Sprintf("repository-environment-%s-%d", id, environment.Revision)
		if command.Environment != "" {
			eventID = fmt.Sprintf("repository-environment-%s-%s-%d", id, command.Environment, environment.Revision)
		}
		_, err = appendDomainEventTx(tx, DomainEvent{ID: eventID, Type: "repository.environment_changed", Timestamp: now, Actor: model.OperatorUser, Payload: payload})
		return err
	})
	return result, err
}
