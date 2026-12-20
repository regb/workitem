package coordinator

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/model"
)

func TestBlockerSweepUsesPromptTime(t *testing.T) {
	for _, tc := range []struct {
		name     string
		native   string
		accepted bool
		followUp bool
		cancel   bool
	}{
		{name: "delayed import of native prompt", native: "old"},
		{name: "delayed save of originating API prompt", native: "linked"},
		{name: "another blocker's follow-up", native: "linked", accepted: true, followUp: true},
		{name: "later native prompt", native: "new", cancel: true},
		{name: "later accepted API prompt not yet saved", accepted: true, cancel: true},
		{name: "reservation without acceptance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			db, root, path, _ := conversationFixture(t, "pi", nil)
			until := now.Add(time.Hour)
			receipt := APIMessageReceipt{ItemID: importTestID, MessageID: "request", RuntimeID: "owner", Generation: 1, CreatedAt: now.Add(time.Second)}
			if tc.native == "linked" && !tc.followUp {
				receipt.CreatedAt, receipt.Accepted = now.Add(-time.Second), true
			}
			receipt.BlockerFollowUp = tc.followUp
			if err := db.RecordAPIMessage(receipt); err != nil {
				t.Fatal(err)
			}
			if _, err := runCommand(t, db, ManifestCommand{ID: "wait", Type: CommandBlockerAdd, ItemID: importTestID, Blockers: []model.Blocker{{Kind: model.BlockerTime, Until: &until, FollowUp: "Wake up"}}, CreatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if tc.accepted {
				receipt.Accepted = true
				if err := db.RecordAPIMessage(receipt); err != nil {
					t.Fatal(err)
				}
			}
			if tc.native != "" {
				nativeAt := now.Add(time.Second)
				if tc.native == "old" {
					nativeAt = now.Add(-time.Second)
				}
				// The native driver did not have a record ready to index
				// when the blocker was added.
				line := fmt.Sprintf("{\"type\":\"message\",\"id\":\"native-1\",\"timestamp\":%q,\"message\":{\"role\":\"user\"}}\n", nativeAt.Format(time.RFC3339Nano))
				if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
					t.Fatal(err)
				}
				if report, err := ImportConversations(t.Context(), db, root, testConversationDecoders); err != nil || report.EntriesScanned != 1 {
					t.Fatalf("import: %+v, %v", report, err)
				}
			}
			if tc.native == "linked" {
				// Linking can arrive after the import. An API prompt's
				// own receipt, not the timestamp of this event or the
				// transcript entry, gives the time of the request.
				seedRuntimeOwner(t, db, importTestID, receipt.RuntimeID)
				event := RuntimeSemanticEvent{ID: "late-link", WorkItemID: importTestID, RuntimeID: receipt.RuntimeID, RequestID: receipt.MessageID, Type: agent.EventPromptSaved, Timestamp: now.Add(2 * time.Second), NativeIDs: []string{"native-1"}}
				if _, err := IngestRuntimeEvent(t.Context(), db, event); err != nil {
					t.Fatal(err)
				}
			}
			want := 0
			if tc.cancel {
				want = 1
			}
			if n, err := db.SweepBlockers(now.Add(time.Minute)); err != nil || n != want {
				t.Fatalf("sweep cleared %d, want %d (err %v)", n, want, err)
			}
			m, err := db.CanonicalManifest(importTestID)
			if err != nil || len(m.Manifest.FollowUps) != 0 || len(m.Manifest.Blockers) != 1-want {
				t.Fatalf("manifest after prompt sweep: %+v (err %v)", m.Manifest, err)
			}
			if !tc.cancel {
				if n, err := db.SweepBlockers(until); err != nil || n != 1 {
					t.Fatalf("expiry cleared %d, err %v", n, err)
				}
				m, err = db.CanonicalManifest(importTestID)
				if err != nil || len(m.Manifest.FollowUps) != 1 {
					t.Fatalf("expiry did not arm the follow-up: %+v (%v)", m.Manifest, err)
				}
			}
		})
	}
}
