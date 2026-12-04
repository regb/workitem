package coordinator

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

var bucketPromptTemplates = []byte("prompt_templates")

func templateKey(repo, name string) []byte { return []byte(repo + ":" + name) }

// ListPromptTemplates returns effective templates, with repository overrides.
func (d *Database) ListPromptTemplates(repo string) ([]model.PromptTemplate, error) {
	values := map[string]model.PromptTemplate{}
	err := d.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPromptTemplates)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, raw []byte) error {
			var t model.PromptTemplate
			if err := json.Unmarshal(raw, &t); err != nil {
				return fmt.Errorf("decode prompt template: %w", err)
			}
			if t.RepositoryID != "" && t.RepositoryID != repo {
				return nil
			}
			if old, ok := values[t.Name]; !ok || old.RepositoryID == "" {
				values[t.Name] = t
			}
			return nil
		})
	})
	out := make([]model.PromptTemplate, 0, len(values))
	for _, t := range values {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (d *Database) PromptTemplate(repo, name string, exact bool) (model.PromptTemplate, bool, error) {
	var out model.PromptTemplate
	found := false
	err := d.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPromptTemplates)
		if b == nil {
			return nil
		}
		raw := b.Get(templateKey(repo, name))
		if raw == nil && !exact && repo != "" {
			raw = b.Get(templateKey("", name))
		}
		if raw == nil {
			return nil
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("decode prompt template: %w", err)
		}
		found = true
		return nil
	})
	return out, found, err
}

func (d *Database) PutPromptTemplate(value model.PromptTemplate, expected uint32) (model.PromptTemplate, error) {
	if err := value.Validate(); err != nil {
		return value, err
	}
	err := d.updateNotify(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketPromptTemplates)
		if err != nil {
			return err
		}
		var old model.PromptTemplate
		raw := b.Get(templateKey(value.RepositoryID, value.Name))
		if raw != nil {
			if err := json.Unmarshal(raw, &old); err != nil {
				return err
			}
		}
		if expected != 0 && expected != old.Revision {
			return apperr.Stalef("prompt template changed; reload and try again")
		}
		if raw == nil && b.Stats().KeyN >= 1000 {
			return fmt.Errorf("at most 1000 prompt templates")
		}
		value.Revision = old.Revision + 1
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		previous := append([]byte(nil), raw...)
		if err := b.Put(templateKey(value.RepositoryID, value.Name), encoded); err != nil {
			return err
		}
		return validateTemplateGraph(b, value, previous)
	})
	return value, err
}

func (d *Database) DeletePromptTemplate(repo, name string, expected uint32, force ...bool) error {
	return d.updateNotify(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPromptTemplates)
		if b == nil {
			return nil
		}
		raw := b.Get(templateKey(repo, name))
		if raw == nil {
			return nil
		}
		var old model.PromptTemplate
		if err := json.Unmarshal(raw, &old); err != nil {
			return err
		}
		if expected != 0 && expected != old.Revision {
			return apperr.Stalef("prompt template changed; reload and try again")
		}
		if len(force) == 0 || !force[0] {
			var includers []string
			err := b.ForEach(func(_, raw []byte) error {
				var t model.PromptTemplate
				if err := json.Unmarshal(raw, &t); err != nil {
					return err
				}
				if t.RepositoryID == repo && t.Name == name {
					return nil
				}
				uses, err := templateIncludes(b, t, repo, name, map[string]bool{})
				if err != nil {
					return err
				}
				if uses {
					label := t.Name
					if t.RepositoryID != "" {
						label = t.RepositoryID + "/" + label
					}
					includers = append(includers, label)
				}
				return nil
			})
			if err != nil {
				return err
			}
			if len(includers) > 0 {
				sort.Strings(includers)
				return fmt.Errorf("template is included by %v; use force to delete", includers)
			}
		}
		return b.Delete(templateKey(repo, name))
	})
}
