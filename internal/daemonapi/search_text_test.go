package daemonapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
)

type itemDirs string

func (d itemDirs) ItemDir(id string) string { return filepath.Join(string(d), id) }

func writeDescription(t *testing.T, dirs itemDirs, id, text string, changed time.Time) {
	t.Helper()
	if err := os.MkdirAll(dirs.ItemDir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dirs.ItemDir(id), model.DescriptionFilename)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
}

func TestSearchTextsFollowTheirFiles(t *testing.T) {
	dirs := itemDirs(t.TempDir())
	id, err := model.NewID()
	if err != nil {
		t.Fatal(err)
	}
	var texts searchTexts
	old := time.Now().Add(-time.Hour)
	size := func() int { return texts.read(dirs, id).Size() }
	if size() != 0 {
		t.Fatal("an item without a directory has text")
	}
	writeDescription(t, dirs, id, "four", old)
	if got := size(); got != 8 { // As written, and folded.
		t.Fatalf("size %d", got)
	}
	// Kept while the file looks the same: a changed text under the same
	// size and time is not read, which shows the first was kept.
	writeDescription(t, dirs, id, " two", old)
	if got := size(); got != 8 {
		t.Fatalf("read again: size %d", got)
	}
	writeDescription(t, dirs, id, " two", old.Add(time.Second))
	if got := size(); got != 7 {
		t.Fatalf("changed file not read: size %d", got)
	}
	// A file changed just now may change again within the same timestamp.
	now := time.Now().Add(time.Minute)
	writeDescription(t, dirs, id, "four", now)
	size()
	writeDescription(t, dirs, id, " two", now)
	if got := size(); got != 7 {
		t.Fatalf("a fresh file's text was kept: size %d", got)
	}
	if err := os.Remove(filepath.Join(dirs.ItemDir(id), model.DescriptionFilename)); err != nil {
		t.Fatal(err)
	}
	if got := size(); got != 0 {
		t.Fatalf("a removed file keeps its text: size %d", got)
	}
}

func TestSearchTextsAreBounded(t *testing.T) {
	dirs := itemDirs(t.TempDir())
	var texts searchTexts
	text := strings.Repeat("x", 4<<20-16)
	for i := range 12 {
		id, err := model.NewID()
		if err != nil {
			t.Fatal(err)
		}
		writeDescription(t, dirs, id, text+fmt.Sprint(i), time.Now().Add(-time.Hour))
		if texts.read(dirs, id).Size() == 0 {
			t.Fatal("text not read")
		}
	}
	kept := 0
	for _, entry := range texts.texts {
		kept += entry.text.Size()
	}
	if kept != texts.size || kept > maxSearchTextBytes || kept < maxSearchTextBytes/2 {
		t.Fatalf("keeps %d bytes, counts %d, at most %d", kept, texts.size, maxSearchTextBytes)
	}
}
