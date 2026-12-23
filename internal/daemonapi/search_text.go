package daemonapi

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/regb/workitem/internal/app/view"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/itemnotes"
	"github.com/regb/workitem/internal/model"
)

const (
	// maxSearchTextBytes bounds the text searches keep in memory.
	maxSearchTextBytes = 64 << 20
	// settledAfter is how old a file's last change must be for its text to
	// be kept: a file system with coarse timestamps may give a change made
	// right after it the same one.
	settledAfter = 2 * time.Second
)

// searchTexts keeps the descriptions and notes that searches read, until
// their files change. People edit descriptions outside wi, so the files, not
// wi's own writes, say when.
type searchTexts struct {
	mu    sync.Mutex
	texts map[string]searchText
	size  int
}

type searchText struct {
	text view.SearchText
	// files are the description and the notes log, nil when absent.
	files [2]fs.FileInfo
}

// read returns an item's text. What cannot be read is empty.
func (c *searchTexts) read(store interface{ ItemDir(string) string }, itemID string) view.SearchText {
	dir := store.ItemDir(itemID)
	// The files are inspected before they are read: a change in between
	// shows at the next search.
	var files [2]fs.FileInfo
	settled := true
	for i, path := range [...]string{filepath.Join(dir, model.DescriptionFilename), filepath.Join(dir, itemnotes.NotesFilename)} {
		info, err := os.Lstat(path)
		if err != nil {
			settled = settled && errors.Is(err, fs.ErrNotExist)
			continue
		}
		files[i] = info
		settled = settled && time.Since(info.ModTime()) > settledAfter
	}
	c.mu.Lock()
	kept, found := c.texts[itemID]
	c.mu.Unlock()
	if found && settled && sameFiles(kept.files, files) {
		return kept.text
	}
	description, descriptionErr := coordinator.ReadEditDescription(store, itemID)
	log, notesErr := itemnotes.Read(dir)
	notes := []string{}
	for _, n := range log {
		notes = append(notes, n.Text)
		if n.Attachment != nil {
			notes = append(notes, n.Attachment.Name)
		}
	}
	text := view.NewSearchText(description, notes)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop(itemID)
	if !settled || descriptionErr != nil || notesErr != nil || text.Size() > maxSearchTextBytes {
		return text
	}
	// A search reads items in the same order each time, so dropping the
	// oldest would drop just what the next one needs: drop any.
	for other := range c.texts {
		if c.size+text.Size() <= maxSearchTextBytes {
			break
		}
		c.drop(other)
	}
	if c.texts == nil {
		c.texts = map[string]searchText{}
	}
	c.texts[itemID] = searchText{text: text, files: files}
	c.size += text.Size()
	return text
}

// drop forgets an item's text. The caller holds mu.
func (c *searchTexts) drop(itemID string) {
	c.size -= c.texts[itemID].text.Size()
	delete(c.texts, itemID)
}

// sameFiles reports whether files are still the ones a text was read from.
func sameFiles(a, b [2]fs.FileInfo) bool {
	for i := range a {
		if a[i] == nil || b[i] == nil {
			if a[i] != b[i] {
				return false
			}
			continue
		}
		if !os.SameFile(a[i], b[i]) || a[i].Mode() != b[i].Mode() || a[i].Size() != b[i].Size() || !a[i].ModTime().Equal(b[i].ModTime()) {
			return false
		}
	}
	return true
}
