package coordinator

import (
	"encoding/json"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

func templateBucketLookup(b *bolt.Bucket) model.PromptLookup {
	return func(repo, name string) (model.PromptTemplate, bool, error) {
		var t model.PromptTemplate
		raw := b.Get(templateKey(repo, name))
		if raw == nil && repo != "" {
			raw = b.Get(templateKey("", name))
		}
		if raw == nil {
			return t, false, nil
		}
		err := json.Unmarshal(raw, &t)
		return t, true, err
	}
}
func validateTemplateGraph(b *bolt.Bucket, changed model.PromptTemplate, previous []byte) error {
	oldLookup := func(repo, name string) (model.PromptTemplate, bool, error) {
		var t model.PromptTemplate
		read := func(scope string) []byte {
			if scope == changed.RepositoryID && name == changed.Name {
				return previous
			}
			return b.Get(templateKey(scope, name))
		}
		raw := read(repo)
		if len(raw) == 0 && repo != "" {
			raw = read("")
		}
		if len(raw) == 0 {
			return t, false, nil
		}
		err := json.Unmarshal(raw, &t)
		return t, true, err
	}
	return b.ForEach(func(_, raw []byte) error {
		var t model.PromptTemplate
		if err := json.Unmarshal(raw, &t); err != nil {
			return err
		}
		_, err := model.PlanPromptTemplate(t, t.RepositoryID, templateBucketLookup(b))
		if err != nil {
			if t.Name != changed.Name || t.RepositoryID != changed.RepositoryID {
				if _, oldErr := model.PlanPromptTemplate(t, t.RepositoryID, oldLookup); oldErr != nil {
					return nil
				}
			}
			return apperr.Invalidf("%s", err)
		}
		return nil
	})
}

// Follow even a graph left incomplete by a forced deletion.
func templateIncludes(b *bolt.Bucket, t model.PromptTemplate, repo, name string, seen map[string]bool) (bool, error) {
	key := t.RepositoryID + ":" + t.Name
	if seen[key] {
		return false, nil
	}
	seen[key] = true
	names, err := model.PromptTemplateIncludeNames(t.Content)
	if err != nil {
		return false, err
	}
	for _, included := range names {
		child, found, err := templateBucketLookup(b)(t.RepositoryID, included)
		if err != nil {
			return false, err
		}
		if !found {
			continue
		}
		if child.RepositoryID == repo && child.Name == name {
			return true, nil
		}
		uses, err := templateIncludes(b, child, repo, name, seen)
		if err != nil || uses {
			return uses, err
		}
	}
	return false, nil
}

func (d *Database) PlanPromptTemplate(t model.PromptTemplate, repository string) (*model.PromptPlan, error) {
	var plan *model.PromptPlan
	err := d.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPromptTemplates)
		lookup := func(repo, name string) (model.PromptTemplate, bool, error) {
			if b == nil {
				return model.PromptTemplate{}, false, nil
			}
			return templateBucketLookup(b)(repo, name)
		}
		var err error
		plan, err = model.PlanPromptTemplate(t, repository, lookup)
		return err
	})
	return plan, err
}
