package coordinator

import (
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
	PlacementProfilesProjection  = "placement_profiles"
	MethodPlacementProfiles      = "placement_profiles"
	MethodChangePlacementProfile = "placement_profile_change"
	placementProfilesKey         = "profiles"
	maxPlacementProfiles         = 100
	maxPlacementProfilesBytes    = 256 << 10
)

// ChangePlacementProfileCommand adds or replaces one placement profile (Put) or removes
// one (Remove). Placementes already created keep the settings they were made with.
type ChangePlacementProfileCommand struct {
	InitializeOwner bool   `json:"initialize_owner,omitempty"`
	Actor           string `json:"actor"`
	RepositoryID    string `json:"repository_id,omitempty"`
	DefaultProfile  string `json:"default_profile,omitempty"`
	// SetDefault makes DefaultProfile the installation's default.
	SetDefault       bool                    `json:"set_default,omitempty"`
	ExpectedRevision *uint64                 `json:"expected_revision,omitempty"`
	Put              *model.PlacementProfile `json:"put,omitempty"`
	Remove           string                  `json:"remove,omitempty"`
}

func (c *Client) PlacementProfiles(ctx context.Context) (model.PlacementProfiles, error) {
	var result model.PlacementProfiles
	err := c.Call(ctx, MethodPlacementProfiles, struct{}{}, &result)
	return result, err
}

func (c *Client) ChangePlacementProfile(ctx context.Context, command ChangePlacementProfileCommand) (model.PlacementProfiles, error) {
	var result model.PlacementProfiles
	err := c.Call(ctx, MethodChangePlacementProfile, command, &result)
	return result, err
}

// The profiles record is canonical state kept in the projections bucket, as
// agent profiles are; its events record only which profile changed.
func readPlacementProfilesTx(tx *bolt.Tx) (model.PlacementProfiles, error) {
	record := model.PlacementProfiles{Profiles: []model.PlacementProfile{}}
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(PlacementProfilesProjection))
	if bucket == nil {
		return record, nil
	}
	raw := bucket.Get([]byte(placementProfilesKey))
	if raw == nil {
		return record, nil
	}
	if len(raw) > maxPlacementProfilesBytes {
		return record, fmt.Errorf("placement profiles exceed storage bound")
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return record, fmt.Errorf("decode placement profiles: %w", err)
	}
	if record.Owner != "" && (!strings.HasPrefix(record.Owner, "wi-") || !model.ValidID(strings.ToUpper(strings.TrimPrefix(record.Owner, "wi-")))) {
		return record, fmt.Errorf("invalid placement owner")
	}
	if record.Revision == 0 || len(record.Profiles) > maxPlacementProfiles {
		return record, fmt.Errorf("invalid placement profiles revision or count")
	}
	seen := map[string]bool{}
	for _, p := range record.Profiles {
		if err := p.Validate(); err != nil {
			return record, fmt.Errorf("invalid stored placement profile: %w", err)
		}
		if seen[p.Name] {
			return record, fmt.Errorf("duplicate stored placement profile")
		}
		seen[p.Name] = true
	}
	if record.Default != "" {
		if _, ok := record.Find(record.Default); !ok {
			return record, fmt.Errorf("invalid installation default placement profile")
		}
	}
	for repo, name := range record.RepositoryDefaults {
		if !model.ValidID(repo) {
			return record, fmt.Errorf("invalid placement default repository")
		}
		if name != "" {
			if _, ok := record.Find(name); !ok {
				return record, fmt.Errorf("invalid placement default profile")
			}
		}
	}
	if record.Profiles == nil {
		record.Profiles = []model.PlacementProfile{}
	}
	return record, nil
}

func (d *Database) PlacementProfiles() (model.PlacementProfiles, error) {
	var result model.PlacementProfiles
	err := d.db.View(func(tx *bolt.Tx) (err error) {
		result, err = readPlacementProfilesTx(tx)
		return err
	})
	return result, err
}

// ChangePlacementProfile applies one change and records which profile changed.
func (d *Database) ChangePlacementProfile(command ChangePlacementProfileCommand) (model.PlacementProfiles, error) {
	changes := 0
	for _, set := range []bool{command.Put != nil, command.Remove != "", command.RepositoryID != "", command.SetDefault, command.InitializeOwner} {
		if set {
			changes++
		}
	}
	if changes != 1 {
		return model.PlacementProfiles{}, fmt.Errorf("a placement profile change adds or replaces one profile, or removes one")
	}
	if command.Remove == model.ExecutorLocal {
		return model.PlacementProfiles{}, fmt.Errorf("local is a built-in placement profile")
	}
	if command.Put != nil {
		if err := command.Put.Validate(); err != nil {
			return model.PlacementProfiles{}, err
		}
	}
	if command.Actor == "" {
		command.Actor = model.SystemActor
	}
	var result model.PlacementProfiles
	err := d.updateNotify(func(tx *bolt.Tx) error {
		profiles, err := readPlacementProfilesTx(tx)
		if err != nil {
			return err
		}
		if command.ExpectedRevision != nil && *command.ExpectedRevision != profiles.Revision {
			return apperr.Stalef("the placement profiles changed since they were read; reload and try again")
		}
		name, action := "", ""
		if command.InitializeOwner {
			if profiles.Owner != "" {
				result = profiles
				return nil
			}
			owner, err := model.NewID()
			if err != nil {
				return err
			}
			profiles.Owner = "wi-" + strings.ToLower(owner)
			name, action = profiles.Owner, "owner"
		} else if command.SetDefault {
			if command.DefaultProfile != "" {
				if _, ok := profiles.Find(command.DefaultProfile); !ok {
					return fmt.Errorf("no placement profile %s", command.DefaultProfile)
				}
			}
			profiles.Default = command.DefaultProfile
			name, action = profiles.DefaultFor(""), "installation_default"
		} else if command.RepositoryID != "" {
			if !model.ValidID(command.RepositoryID) {
				return fmt.Errorf("invalid repository ID")
			}
			if command.DefaultProfile != "" {
				if _, ok := profiles.Find(command.DefaultProfile); !ok {
					return fmt.Errorf("no placement profile %s", command.DefaultProfile)
				}
			}
			if profiles.RepositoryDefaults == nil {
				profiles.RepositoryDefaults = map[string]string{}
			}
			profiles.RepositoryDefaults[command.RepositoryID] = command.DefaultProfile
			name, action = command.RepositoryID, "default"
		} else if command.Put != nil {
			name, action = command.Put.Name, "put"
			at := slices.IndexFunc(profiles.Profiles, func(p model.PlacementProfile) bool { return p.Name == name })
			if at >= 0 {
				profiles.Profiles[at] = *command.Put
			} else {
				if len(profiles.Profiles) >= maxPlacementProfiles {
					return fmt.Errorf("at most %d placement profiles", maxPlacementProfiles)
				}
				profiles.Profiles = append(profiles.Profiles, *command.Put)
			}
		} else {
			name, action = command.Remove, "remove"
			if profiles.Default == name {
				return fmt.Errorf("placement profile is the installation's default")
			}
			for _, p := range profiles.RepositoryDefaults {
				if p == name {
					return fmt.Errorf("placement profile is a repository default")
				}
			}
			if _, ok := profiles.Find(name); !ok {
				return fmt.Errorf("no placement profile %s", name)
			}
			waiting, err := unclaimedItemsNamingPlacementTx(tx, name)
			if err != nil {
				return err
			}
			if len(waiting) > 0 {
				return fmt.Errorf("placement profile %s is named by items that have not claimed a workspace yet: %s; place them on another profile with wi start --place, or close them", name, strings.Join(waiting, ", "))
			}
			profiles.Profiles = slices.DeleteFunc(profiles.Profiles, func(p model.PlacementProfile) bool { return p.Name == name })
		}
		if profiles.Revision == ^uint64(0) {
			return fmt.Errorf("placement profiles revision exhausted")
		}
		profiles.Revision++
		data, err := json.Marshal(profiles)
		if err != nil {
			return err
		}
		if len(data) > maxPlacementProfilesBytes {
			return fmt.Errorf("placement profiles exceed 256 KiB")
		}
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(PlacementProfilesProjection))
		if err != nil {
			return err
		}
		if err := bucket.Put([]byte(placementProfilesKey), data); err != nil {
			return err
		}
		result = profiles
		payload, _ := json.Marshal(map[string]any{"profile": name, "change": action, "revision": profiles.Revision})
		_, err = appendDomainEventTx(tx, DomainEvent{ID: fmt.Sprintf("placement-profiles-%d", profiles.Revision), Type: "placement_profile.changed", Timestamp: time.Now().UTC(), Actor: command.Actor, Payload: payload})
		return err
	})
	return result, err
}

// unclaimedItemsNamingPlacementTx lists open items that would claim their
// next workspace with the named profile. Claimed items keep their pinned
// settings. Closed items do not hold a profile back: reopening one whose
// profile is gone fails with "not found".
func unclaimedItemsNamingPlacementTx(tx *bolt.Tx, name string) ([]string, error) {
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(ManifestProjection))
	if bucket == nil {
		return nil, nil
	}
	var waiting []string
	err := bucket.ForEach(func(id, raw []byte) error {
		var m model.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("decode manifest projection %s: %w", id, err)
		}
		if m.State != model.StateClosed && m.Checkout.Claim == nil && m.PlacementProfileName() == name {
			waiting = append(waiting, m.ID)
		}
		return nil
	})
	return waiting, err
}
