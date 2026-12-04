package coordinator

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
)

func TestStoreManifestCannotRewriteRenderRecord(t *testing.T) {
	for _, change := range []string{"add", "remove", "hash", "source"} {
		t.Run(change, func(t *testing.T) {
			now := time.Now().UTC()
			m := model.NewManifest(importTestID, "render", "Render", nil, false, now, model.Repository{}, model.Checkout{})
			record := &model.PromptRenderRecord{BodySHA256: strings.Repeat("a", 64), Sources: []model.PromptRenderSource{{Name: "review", Revision: 4}}}
			if change != "add" {
				m.RenderRecord = record
			}
			db, _ := itemDatabase(t, m)
			canonical, err := db.CanonicalManifest(m.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "add":
				m.RenderRecord = record
			case "remove":
				m.RenderRecord = nil
			case "hash":
				m.RenderRecord.BodySHA256 = strings.Repeat("b", 64)
			case "source":
				m.RenderRecord.Sources[0].Revision++
			}
			payload, _ := json.Marshal(m)
			command := StoreCommand{ID: "rewrite-render", ProtocolVersion: ProtocolVersion, Operation: StoreManifestSave, ItemID: m.ID, ExpectedRevision: &canonical.Revision, PayloadDigest: StorePayloadDigest(payload), CreatedAt: now}
			if err := StageStoreMutation(db, command, payload); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecuteStoreCommand(command, payload); err == nil || !strings.Contains(err.Error(), "render record is immutable") {
				t.Fatalf("rewrite render: %v", err)
			}
		})
	}
}
