package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

const placementSourcesProjection = "placement_sources"
const MethodPlacementSources = "placement_sources"
const MethodRememberPlacementSource = "placement_source_remember"

func (c *Client) PlacementSources(ctx context.Context) ([]model.PlacementSource, error) {
	var out []model.PlacementSource
	err := c.Call(ctx, MethodPlacementSources, struct{}{}, &out)
	return out, err
}
func (c *Client) RememberPlacementSource(ctx context.Context, source model.PlacementSource) error {
	return c.Call(ctx, MethodRememberPlacementSource, source, &struct{}{})
}
func (d *Database) RememberPlacementSource(source model.PlacementSource) error {
	return d.updateNotify(func(tx *bolt.Tx) error { return rememberPlacementSourceTx(tx, source) })
}

// Remember sources before driver create so forced release, profile deletion,
// and an interrupted create cannot make their orphans undiscoverable. These
// contain only trusted invocation/configuration, never driver-reported handles.
func recordPlacementSourceTx(tx *bolt.Tx, m model.Manifest) error {
	c := m.Checkout.Claim
	if c == nil || c.Placement == nil || c.Placement.Driver == "host" {
		return nil
	}
	p := c.Placement
	source := model.PlacementSource{Driver: p.Driver, Config: p.Config, Command: p.DriverCommand, Path: p.DriverPath}
	return rememberPlacementSourceTx(tx, source)
}

// validPlacementSource needs a command, except for the drivers built into
// the daemon (the process sandboxes).
func validPlacementSource(source model.PlacementSource) bool {
	return model.ValidPlacementProfileName(source.Driver) && source.Driver != "host" && (len(source.Command) > 0 || model.BuiltInSandboxDriver(source.Driver))
}

func rememberPlacementSourceTx(tx *bolt.Tx, source model.PlacementSource) error {
	if !validPlacementSource(source) {
		return fmt.Errorf("invalid placement driver source")
	}
	raw, err := json.Marshal(source)
	if err != nil {
		return err
	}
	if len(raw) > 256<<10 {
		return fmt.Errorf("placement driver source exceeds 256 KiB")
	}
	sum := sha256.Sum256(raw)
	key := []byte(hex.EncodeToString(sum[:]))
	bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(placementSourcesProjection))
	if err != nil {
		return err
	}
	if bucket.Get(key) == nil && bucket.Stats().KeyN >= 1024 {
		return fmt.Errorf("placement driver source history exceeds 1024 configurations")
	}
	return bucket.Put(key, raw)
}
func (d *Database) PlacementSources() ([]model.PlacementSource, error) {
	out := []model.PlacementSource{}
	err := d.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(placementSourcesProjection))
		if bucket == nil {
			return nil
		}
		return bucket.ForEach(func(_, raw []byte) error {
			if len(raw) > 256<<10 {
				return fmt.Errorf("placement driver source exceeds storage bound")
			}
			var source model.PlacementSource
			if err := json.Unmarshal(raw, &source); err != nil {
				return err
			}
			if !validPlacementSource(source) {
				return fmt.Errorf("invalid stored placement driver source")
			}
			out = append(out, source)
			return nil
		})
	})
	return out, err
}
