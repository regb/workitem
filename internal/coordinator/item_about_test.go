package coordinator

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
)

func TestStoreManifestCannotRewriteAbout(t *testing.T) {
	for _, change := range []string{"add", "remove", "target", "revision"} {
		t.Run(change, func(t *testing.T) {
			now := time.Now().UTC()
			m := model.NewManifest(importTestID, "about", "About", nil, false, now, model.Repository{}, model.Checkout{})
			if change != "add" {
				m.About = &model.ItemAbout{ItemID: importTestID, Revision: "r1"}
			}
			db, _ := itemDatabase(t, m)
			canonical, err := db.CanonicalManifest(m.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "add":
				m.About = &model.ItemAbout{ItemID: importTestID}
			case "remove":
				m.About = nil
			case "target":
				m.About = &model.ItemAbout{ItemID: "01M4RGTJXPRJCEVN3TZVE18W5X", Revision: "r1"}
			case "revision":
				m.About = &model.ItemAbout{ItemID: importTestID, Revision: "r2"}
			}
			payload, _ := json.Marshal(m)
			command := StoreCommand{ID: "rewrite-about", ProtocolVersion: ProtocolVersion, Operation: StoreManifestSave, ItemID: m.ID, ExpectedRevision: &canonical.Revision, PayloadDigest: StorePayloadDigest(payload), CreatedAt: now}
			if err := StageStoreMutation(db, command, payload); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecuteStoreCommand(command, payload); err == nil || !strings.Contains(err.Error(), "about target and revision are immutable") {
				t.Fatalf("rewrite about: %v", err)
			}
		})
	}
}
