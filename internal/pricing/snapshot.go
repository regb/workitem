package pricing

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/regb/workitem/internal/model"
)

// Snapshot is the prices a build carries, used until the daemon first reads
// the catalog itself.
type Snapshot struct {
	// Source is where the prices were read, and TakenAt when.
	Source  string             `json:"source"`
	TakenAt time.Time          `json:"taken_at"`
	Prices  []model.ModelPrice `json:"prices"`
}

// snapshotData is written by scripts/update-prices.
//
//go:embed snapshot.json
var snapshotData []byte

var builtin = sync.OnceValue(func() Snapshot {
	var s Snapshot
	if err := json.Unmarshal(snapshotData, &s); err != nil {
		panic(fmt.Sprintf("the embedded model prices: %v", err))
	}
	return s
})

// Builtin is the snapshot of this build.
func Builtin() Snapshot {
	s := builtin()
	s.Prices = slices.Clone(s.Prices)
	return s
}

// Encode writes a snapshot with one price per line, so that its changes can
// be reviewed.
func (s Snapshot) Encode() ([]byte, error) {
	source, err := json.Marshal(s.Source)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "{\"source\":%s,\"taken_at\":%q,\"prices\":[", source, s.TakenAt.UTC().Format(time.RFC3339))
	for i, price := range s.Prices {
		line, err := json.Marshal(price)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out.WriteByte(',')
		}
		out.WriteByte('\n')
		out.Write(line)
	}
	out.WriteString("\n]}\n")
	return out.Bytes(), nil
}
