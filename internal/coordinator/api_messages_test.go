package coordinator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestAPIMessageReceiptSurvivesRestartAndCannotChangeGeneration(t *testing.T) {
	root := t.TempDir()
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	value := APIMessageReceipt{ItemID: "item", MessageID: "opaque-message", RuntimeID: "runtime", Generation: 3, CreatedAt: time.Now().UTC(), Accepted: true}
	if err := db.RecordAPIMessage(value); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, found, err := db.APIMessage(value.ItemID, value.MessageID)
	if err != nil || !found || got.Delivered || !got.Accepted || got.RuntimeID != value.RuntimeID {
		t.Fatalf("pending receipt: %+v %v %v", got, found, err)
	}
	replacement := value
	replacement.RuntimeID = "replacement"
	replacement.Generation++
	if err := db.RecordAPIMessage(replacement); err == nil {
		t.Fatal("pending message moved onto replacement generation")
	}
	value.Accepted = false
	if err := db.RecordAPIMessage(value); err != nil {
		t.Fatal(err)
	}
	got, _, err = db.APIMessage(value.ItemID, value.MessageID)
	if err != nil || !got.Accepted || got.Delivered {
		t.Fatalf("queued acknowledgement regressed or became delivery: %+v %v", got, err)
	}
	value.Delivered = true
	if err := db.RecordAPIMessage(value); err != nil {
		t.Fatal(err)
	}
	value.Delivered = false
	if err := db.RecordAPIMessage(value); err != nil {
		t.Fatal(err)
	}
	got, found, err = db.APIMessage(value.ItemID, value.MessageID)
	if err != nil || !found || !got.Delivered {
		t.Fatalf("delivered receipt regressed: %+v %v %v", got, found, err)
	}
	if err := db.ForgetAPIMessage(value.ItemID, value.MessageID); err != nil {
		t.Fatal(err)
	}
	_, found, err = db.APIMessage(value.ItemID, value.MessageID)
	if err != nil || found {
		t.Fatalf("forgot receipt: %v %v", found, err)
	}
}

// putRaw writes a raw projection value, as an older daemon or a corrupted
// record would have left it.
func putRaw(t *testing.T, db *Database, projection string, key, value []byte) {
	t.Helper()
	if err := db.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(projection))
		if err != nil {
			return err
		}
		return bucket.Put(key, value)
	}); err != nil {
		t.Fatal(err)
	}
}

func countReceipts(t *testing.T, db *Database, itemID string) int {
	t.Helper()
	var n int
	if err := db.db.View(func(tx *bolt.Tx) error {
		receipts, err := itemAPIMessagesTx(tx, itemID)
		n = len(receipts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// Receipts stored under the former hashed keys move to item-scoped keys when
// the database opens, with their envelopes, pruned like new ones; undecodable
// ones are dropped. Opening again leaves them as they are.
func TestAPIMessageReceiptsMigrateToItemScopedKeys(t *testing.T) {
	root := t.TempDir()
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	legacyKey := func(itemID, messageID string) []byte {
		sum := sha256.Sum256([]byte(itemID + "\x00" + messageID))
		return []byte(hex.EncodeToString(sum[:]))
	}
	put := func(value APIMessageReceipt) {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		putRaw(t, db, legacyAPIMessagesProjection, legacyKey(value.ItemID, value.MessageID), data)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	put(APIMessageReceipt{ItemID: "a", MessageID: "pending", RuntimeID: "r", Generation: 2, Accepted: true, CreatedAt: now.Add(-time.Hour)})
	put(APIMessageReceipt{ItemID: "a", MessageID: "enveloped-old", RuntimeID: "r", Generation: 1, Delivered: true, Sender: "item:x", Marker: "0123456789abcdef", CreatedAt: now.Add(-60 * 24 * time.Hour)})
	put(APIMessageReceipt{ItemID: "a", MessageID: "latest", RuntimeID: "r", Generation: 2, Delivered: true, Sender: "user:me", AwaitsReply: true, CreatedAt: now})
	for i := range maxDeliveredAPIMessages + 20 {
		put(APIMessageReceipt{ItemID: "b", MessageID: fmt.Sprintf("m%03d", i), RuntimeID: "r", Generation: 1, Delivered: true, CreatedAt: now.Add(time.Duration(i) * time.Minute)})
	}
	putRaw(t, db, legacyAPIMessagesProjection, []byte("garbage"), []byte("{not json"))
	putRaw(t, db, legacyAPIMessagesProjection, []byte("no-item"), []byte(`{"message_id":"x"}`))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err = OpenDatabase(root)
		if err != nil {
			t.Fatal(err)
		}
		if got, found, err := db.APIMessage("a", "pending"); err != nil || !found || got.Delivered || !got.Accepted || got.Generation != 2 {
			t.Fatalf("pending receipt: %+v %v %v", got, found, err)
		}
		if got, found, err := db.LatestAPIMessage("a"); err != nil || !found || got.MessageID != "latest" || !got.AwaitsReply {
			t.Fatalf("latest receipt: %+v %v %v", got, found, err)
		}
		// Older than the delivered age: the receipt goes, its envelope stays.
		if _, found, err := db.APIMessage("a", "enveloped-old"); err != nil || found {
			t.Fatalf("an old delivered receipt was kept: %v %v", found, err)
		}
		if got, found, err := db.APIMessageByEnvelope("a", "0123456789abcdef"); err != nil || !found || got.MessageID != "enveloped-old" || got.Sender != "item:x" {
			t.Fatalf("envelope: %+v %v %v", got, found, err)
		}
		if n := countReceipts(t, db, "b"); n != maxDeliveredAPIMessages {
			t.Fatalf("item b keeps %d receipts", n)
		}
		if got, _, err := db.LatestAPIMessage("b"); err != nil || got.MessageID != fmt.Sprintf("m%03d", maxDeliveredAPIMessages+19) {
			t.Fatalf("item b latest: %+v %v", got, err)
		}
		if err := db.db.View(func(tx *bolt.Tx) error {
			if tx.Bucket(bucketProjections).Bucket([]byte(legacyAPIMessagesProjection)) != nil {
				t.Fatal("the former projection remains")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Pruning keeps what each reader needs: the latest receipt, recent and
// undelivered ones for retries, and every envelope for history.
func TestAPIMessageReceiptsArePrunedPerItem(t *testing.T) {
	db, err := OpenDatabase(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	record := func(value APIMessageReceipt) {
		t.Helper()
		value.ItemID, value.RuntimeID, value.Generation = "item", "r", 1
		if err := db.RecordAPIMessage(value); err != nil {
			t.Fatal(err)
		}
	}
	record(APIMessageReceipt{MessageID: "stuck", Accepted: true, CreatedAt: start})
	record(APIMessageReceipt{MessageID: "wrapped", Delivered: true, Sender: "item:x", Marker: "00000000000000aa", CreatedAt: start})
	for i := range 2 * maxDeliveredAPIMessages {
		record(APIMessageReceipt{MessageID: fmt.Sprintf("m%03d", i), Delivered: true, CreatedAt: start.Add(time.Duration(i) * time.Minute)})
	}
	if n := countReceipts(t, db, "item"); n != maxDeliveredAPIMessages+1 {
		t.Fatalf("kept %d receipts, want the latest delivered ones and the undelivered one", n)
	}
	if _, found, _ := db.APIMessage("item", "stuck"); !found {
		t.Fatal("an undelivered receipt was pruned within its age")
	}
	if _, found, _ := db.APIMessage("item", "wrapped"); found {
		t.Fatal("a delivered receipt beyond the count was kept")
	}
	if got, found, err := db.APIMessageByEnvelope("item", "00000000000000aa"); err != nil || !found || got.Sender != "item:x" {
		t.Fatalf("envelope of a pruned receipt: %+v %v %v", got, found, err)
	}
	// Ages count from the item's latest receipt: a month later, the
	// undelivered one and every delivered one but the latest go.
	record(APIMessageReceipt{MessageID: "later", Delivered: true, CreatedAt: start.Add(undeliveredAPIMessageAge + 24*time.Hour)})
	if n := countReceipts(t, db, "item"); n != 1 {
		t.Fatalf("kept %d receipts a month later", n)
	}
	if got, _, _ := db.LatestAPIMessage("item"); got.MessageID != "later" {
		t.Fatalf("latest: %+v", got)
	}
	// A refused send never reached the agent: its envelope goes too.
	record(APIMessageReceipt{MessageID: "refused", Sender: "item:y", Marker: "00000000000000bb", CreatedAt: start.Add(undeliveredAPIMessageAge + 25*time.Hour)})
	if err := db.ForgetAPIMessage("item", "refused"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.APIMessageByEnvelope("item", "00000000000000bb"); found {
		t.Fatal("a refused message's envelope remains")
	}
}

// Closing an item keeps its latest and undelivered receipts and its
// envelopes; deleting it removes all of them, and no other item's.
func TestAPIMessageReceiptsOnCloseAndDelete(t *testing.T) {
	now := time.Now().UTC()
	other := "01KZYHGDCECSFS4BJ2SNTQP49W"
	db, _ := itemDatabase(t, testManifest(importTestID, "item", "Item", now), testManifest(other, "other", "Other", now))
	for _, itemID := range []string{importTestID, other} {
		for i, value := range []APIMessageReceipt{
			{MessageID: "pending", Accepted: true},
			{MessageID: "wrapped", Delivered: true, Sender: "item:x", Marker: "00000000000000aa"},
			{MessageID: "plain", Delivered: true},
			{MessageID: "latest", Delivered: true},
		} {
			value.ItemID, value.RuntimeID, value.Generation, value.CreatedAt = itemID, "r", 1, now.Add(time.Duration(i)*time.Second)
			if err := db.RecordAPIMessage(value); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := runCommand(t, db, ManifestCommand{ID: "close", Type: CommandStateSet, ItemID: importTestID, TargetState: model.StateClosed, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"pending": true, "wrapped": false, "plain": false, "latest": true} {
		if _, found, err := db.APIMessage(importTestID, id); err != nil || found != want {
			t.Fatalf("closed item receipt %s: found %v, want %v (%v)", id, found, want, err)
		}
	}
	if _, found, _ := db.APIMessageByEnvelope(importTestID, "00000000000000aa"); !found {
		t.Fatal("closing removed an envelope")
	}
	if n := countReceipts(t, db, other); n != 4 {
		t.Fatalf("closing pruned another item: %d", n)
	}
	canonical, err := db.CanonicalManifest(importTestID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecuteStoreCommand(StoreCommand{ID: "delete", ProtocolVersion: ProtocolVersion, Operation: StoreItemDelete, ItemID: importTestID, ExpectedRevision: &canonical.Revision, PayloadDigest: StorePayloadDigest(nil)}, nil); err != nil {
		t.Fatal(err)
	}
	if n := countReceipts(t, db, importTestID); n != 0 {
		t.Fatalf("deleted item keeps %d receipts", n)
	}
	if _, found, _ := db.APIMessageByEnvelope(importTestID, "00000000000000aa"); found {
		t.Fatal("deleted item keeps its envelope")
	}
	if n := countReceipts(t, db, other); n != 4 {
		t.Fatalf("deleting pruned another item: %d", n)
	}
	if _, found, _ := db.APIMessageByEnvelope(other, "00000000000000aa"); !found {
		t.Fatal("deleting removed another item's envelope")
	}
}

// Readers look at their item's receipts only: another item's, however many
// or however broken, neither show nor fail the read.
func TestAPIMessageReadsAreItemScoped(t *testing.T) {
	db, err := OpenDatabase(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	if err := db.RecordAPIMessage(APIMessageReceipt{ItemID: "item", MessageID: "mine", Delivered: true, Sender: "item:x", Marker: "00000000000000aa", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordAPIMessage(APIMessageReceipt{ItemID: "item2", MessageID: "theirs", Delivered: true, CreatedAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// Undecodable values under other items' keys, including one whose ID
	// extends this item's, would fail any read that scanned them.
	for _, key := range []string{"item2\x00broken", "iteM\x00broken", "item\x01broken", "itel\x00broken"} {
		putRaw(t, db, apiMessagesProjection, []byte(key), []byte("{not json"))
	}
	if got, found, err := db.LatestAPIMessage("item"); err != nil || !found || got.MessageID != "mine" {
		t.Fatalf("latest: %+v %v %v", got, found, err)
	}
	if _, found, err := db.APIMessageByEnvelope("item2", "00000000000000aa"); err != nil || found {
		t.Fatalf("another item's envelope: %v %v", found, err)
	}
	if err := db.RecordAPIMessage(APIMessageReceipt{ItemID: "item", MessageID: "next", Delivered: true, CreatedAt: now.Add(time.Minute)}); err != nil {
		t.Fatalf("pruning scanned another item: %v", err)
	}
	if _, found, err := db.LatestAPIMessage("item2"); err == nil || found {
		t.Fatalf("item2's own broken receipt went unnoticed: %v %v", found, err)
	}
}
