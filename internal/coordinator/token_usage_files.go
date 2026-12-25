package coordinator

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/nofollow"
	bolt "go.etcd.io/bbolt"
)

// maxUsageFiles bounds the files one glob finds.
const maxUsageFiles = 4096

// usageEntries places decoded usage records in the file, refusing those of
// lines the driver was not given.
func usageEntries(records []driverprotocol.UsageRecord, ends map[uint64]int64) ([]usageEntry, error) {
	entries := make([]usageEntry, 0, len(records))
	for _, record := range records {
		end, ok := ends[record.Line]
		if !ok {
			return nil, fmt.Errorf("conversation driver returned usage for line %d, which it was not given", record.Line)
		}
		entries = append(entries, usageEntry{UsageRecord: record, End: end})
	}
	return entries, nil
}

// findFiles lists the regular files under dir a driver's glob matches,
// without following links below anchor.
func findFiles(anchor, dir, pattern string) ([]string, error) {
	if pattern == "" || !validSourceKey(pattern) {
		return nil, nil
	}
	dirs := []string{dir}
	parts := strings.Split(pattern, string(filepath.Separator))
	for i, part := range parts {
		last := i == len(parts)-1
		var next []string
		for _, dir := range dirs {
			if !last && !strings.ContainsAny(part, `*?[\`) {
				next = append(next, filepath.Join(dir, part))
				continue
			}
			entries, err := nofollow.ReadDir(anchor, dir)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				if ok, err := filepath.Match(part, entry.Name()); err != nil {
					return nil, err
				} else if ok && (last && entry.Type().IsRegular() || !last && entry.IsDir()) {
					next = append(next, filepath.Join(dir, entry.Name()))
				}
			}
		}
		if len(next) > maxUsageFiles {
			return nil, fmt.Errorf("more than %d files match %s", maxUsageFiles, pattern)
		}
		dirs = next
	}
	slices.Sort(dirs)
	return dirs, nil
}

// usageFilesOf lists the further usage files of a conversation.
func usageFilesOf(conversation importedFile, support driverprotocol.UsageSupport) ([]importedFile, error) {
	dir := filepath.Dir(conversation.path)
	name := strings.TrimSuffix(filepath.Base(conversation.path), filepath.Ext(conversation.path))
	paths, err := findFiles(conversation.anchor, dir, strings.ReplaceAll(support.Files, "{name}", name))
	if err != nil {
		return nil, err
	}
	var files []importedFile
	for _, path := range paths {
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return nil, err
		}
		file := conversation
		file.path, file.source, file.usageOnly = path, filepath.Join(filepath.Dir(conversation.source), relative), true
		if file.info, err = os.Lstat(path); err != nil {
			continue
		}
		files = append(files, file)
	}
	return files, nil
}

// importUsageFiles reads the further usage files of a conversation. It leaves
// them for the rebuild when that has yet to count the conversation itself,
// so that an item does not show its subagents' usage alone.
func importUsageFiles(ctx context.Context, database *Database, conversation importedFile, driver ConversationDriver, apply sync.Locker) []string {
	support := driver.usageSupport(ctx)
	if support.Files == "" {
		return nil
	}
	var source usageSource
	if found, err := database.ReadProjection(UsageSourcesProjection, conversation.source, &source); err != nil {
		return []string{fmt.Sprintf("%s: %v", conversation.itemID, err)}
	} else if !found || source.Uncounted > 0 {
		return nil
	}
	files, err := usageFilesOf(conversation, support)
	if err != nil {
		return []string{fmt.Sprintf("%s: find usage files: %v", conversation.itemID, err)}
	}
	var warnings []string
	for _, file := range files {
		if _, err := importConversationFile(ctx, database, file, driver, apply); err != nil && !errors.Is(err, errImportRaced) {
			warnings = append(warnings, fmt.Sprintf("%s: %s: %v", file.itemID, filepath.Base(file.path), err))
		}
	}
	return warnings
}

// ForkTokenUsage records that an item's conversation was copied to the file
// at the target locator, so that the copied history stays counted once, for
// the conversation that ran it. It runs after the copy and before the item
// changes conversation.
func (s *Server) ForkTokenUsage(ctx context.Context, itemID, targetLocator string) error {
	// What the old conversation holds and is not counted yet would be
	// skipped in the copy.
	if _, err := importConversations(ctx, s.database, s.dataRoot, importOptions{item: itemID, usageFiles: true}, s.conversationDecoders, s.domainMu.as("token usage")); err != nil {
		return err
	}
	source := filepath.Join("items", itemID, filepath.Clean(targetLocator))
	if !validSourceKey(source) {
		return errors.New("invalid conversation source")
	}
	path := filepath.Join(s.dataRoot, source)
	info, err := nofollow.Stat(filepath.Dir(path), path)
	if err != nil {
		return err
	}
	s.domainMu.LockFor("token usage")
	defer s.domainMu.Unlock()
	return s.database.db.Update(func(tx *bolt.Tx) error {
		return putProjectionValue(tx, UsageSourcesProjection, source, usageSource{ItemID: itemID, Start: info.Size(), Covered: info.Size()})
	})
}

// TokenUsageRebuild reports a rebuild.
type TokenUsageRebuild struct {
	Items, Files int
	Requests     int64
	Warnings     []string
}

// RebuildTokenUsage counts again the usage of the items' conversations, all
// of them without items, from their native files: those imported before wi
// counted usage, those an item had before its current one, and those already
// counted. Each request gets the price known now of its own time. Usage whose file is gone and the
// totals of items closed long ago stay as they are.
func (s *Server) RebuildTokenUsage(ctx context.Context, items []string, progress func(done, total int)) (TokenUsageRebuild, error) {
	var report TokenUsageRebuild
	manifests, err := s.database.conversationManifests(false)
	if err != nil {
		return report, err
	}
	if len(items) > 0 {
		manifests = slices.DeleteFunc(manifests, func(m conversationManifest) bool { return !slices.Contains(items, m.ID) })
	}
	for i, manifest := range manifests {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if progress != nil {
			progress(i, len(manifests))
		}
		files, requests, err := s.rebuildItemUsage(ctx, manifest)
		report.Files += files
		report.Requests += requests
		if err != nil {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			report.Warnings = append(report.Warnings, fmt.Sprintf("%s: %v", manifest.ID, err))
			continue
		}
		if files > 0 {
			report.Items++
		}
	}
	if progress != nil {
		progress(len(manifests), len(manifests))
	}
	return report, s.repriceInvocations(items)
}

func (s *Server) rebuildItemUsage(ctx context.Context, manifest conversationManifest) (int, int64, error) {
	driver := s.conversationDecoders[manifest.PrimaryConversation.Driver]
	support := driver.usageSupport(ctx)
	if driver.Decode == nil || support.Coverage == driverprotocol.UsageCoverageNone {
		return 0, 0, nil
	}
	itemDir := filepath.Join(s.dataRoot, "items", manifest.ID)
	current := filepath.Clean(manifest.PrimaryConversation.NativeLocator())
	if !validSourceKey(current) {
		return 0, 0, errors.New("invalid conversation path")
	}
	paths, err := findFiles(itemDir, itemDir, support.Conversations)
	if err != nil {
		return 0, 0, err
	}
	if !slices.Contains(paths, filepath.Join(itemDir, current)) {
		paths = append(paths, filepath.Join(itemDir, current))
	}
	var conversations []importedFile
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		relative, err := filepath.Rel(itemDir, path)
		if err != nil {
			return 0, 0, err
		}
		conversation := *manifest.PrimaryConversation
		conversation.Locator = relative
		conversations = append(conversations, importedFile{path: path, anchor: itemDir, source: filepath.Join("items", manifest.ID, relative), itemID: manifest.ID, conversation: conversation, info: info})
	}
	// Oldest first, and the current one last: a later one may begin with a
	// copy of an earlier one.
	slices.SortStableFunc(conversations, func(a, b importedFile) int {
		if a.conversation.Locator == current {
			return 1
		}
		if b.conversation.Locator == current {
			return -1
		}
		return a.info.ModTime().Compare(b.info.ModTime())
	})
	count, requests := 0, int64(0)
	seen := map[string]bool{}
	for _, conversation := range conversations {
		files, err := usageFilesOf(conversation, support)
		if err != nil {
			return count, requests, err
		}
		for _, file := range append([]importedFile{conversation}, files...) {
			n, err := s.rebuildFileUsage(ctx, file, driver, seen, conversation.conversation.Locator == current)
			if err != nil {
				return count, requests, fmt.Errorf("%s: %w", filepath.Base(file.path), err)
			}
			count++
			requests += n
		}
	}
	return count, requests, nil
}

// rebuildFileUsage counts one file again, up to where the import is. seen
// holds the requests of the item's earlier conversations.
func (s *Server) rebuildFileUsage(ctx context.Context, from importedFile, driver ConversationDriver, seen map[string]bool, imported bool) (int64, error) {
	for attempt := 0; ; attempt++ {
		checkpoint, found, err := s.database.SourceCheckpoint(from.source)
		if err != nil {
			return 0, err
		}
		limit := from.info.Size()
		switch {
		case found:
			limit = checkpoint.Offset
		case from.usageOnly:
			// Importing it counts it, and lets the import go on from there.
			if _, err := importConversationFile(ctx, s.database, from, driver, s.domainMu.as("token usage")); err != nil {
				return 0, err
			}
			return s.sourceRequests(from.source)
		case imported:
			// The import has yet to read it, and will count it.
			return 0, nil
		}
		entries, covered, err := s.readUsage(ctx, from, driver.Decode, limit)
		if err != nil {
			return 0, err
		}
		batch := usageBatch{Source: from.source, ItemID: from.itemID, Harness: from.conversation.Driver, Provider: driver.UsageProvider, Subagents: from.usageOnly, Reset: true, Covered: covered, Entries: entries}
		if !from.usageOnly {
			for _, entry := range entries {
				if entry.Key != "" && seen[entry.Key] {
					batch.Start = entry.End
				}
			}
		}
		raced := false
		err = func() error {
			s.domainMu.LockFor("token usage")
			defer s.domainMu.Unlock()
			now, nowFound, err := s.database.SourceCheckpoint(from.source)
			if err != nil {
				return err
			}
			if nowFound != found || now.Offset != checkpoint.Offset || now.Fingerprint != checkpoint.Fingerprint {
				raced = true
				return nil
			}
			return s.database.db.Update(func(tx *bolt.Tx) error {
				if err := foldUsageTx(tx, batch, s.database.prices(), time.Now(), time.Local); err != nil {
					return err
				}
				return nil
			})
		}()
		if err != nil {
			return 0, err
		}
		if raced {
			if attempt < 4 {
				continue
			}
			return 0, errors.New("the conversation kept growing while it was read; try again")
		}
		if !from.usageOnly {
			for _, entry := range entries {
				if entry.Key != "" {
					seen[entry.Key] = true
				}
			}
		}
		return s.sourceRequests(from.source)
	}
}

// sourceRequests is how many requests a source contributed.
func (s *Server) sourceRequests(source string) (requests int64, err error) {
	err = s.database.db.View(func(tx *bolt.Tx) error {
		return eachUsageBucket(tx, source, func(_ []byte, b usageBucket) error {
			requests += b.Counters.Requests
			return nil
		})
	})
	return requests, err
}

// readUsage decodes the token usage of a file's lines up to a limit.
func (s *Server) readUsage(ctx context.Context, from importedFile, decode ConversationDecoder, limit int64) ([]usageEntry, int64, error) {
	file, err := nofollow.Open(from.anchor, from.path)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(io.LimitReader(file, limit), 64*1024)
	var all []usageEntry
	records := []ConversationRecord{}
	ends := map[uint64]int64{}
	offset, batchStart, line := int64(0), int64(0), uint64(0)
	flush := func() error {
		if len(records) == 0 {
			return nil
		}
		result, err := decode(ctx, from.conversation, records)
		if err != nil {
			return err
		}
		entries, err := usageEntries(result.Usage, ends)
		if err != nil {
			return err
		}
		all = append(all, entries...)
		records = records[:0]
		clear(ends)
		batchStart = offset
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		data, consumed, complete, oversized, err := readBoundedJSONLine(reader, 16<<20)
		if err != nil {
			return nil, 0, err
		}
		if !complete {
			break
		}
		offset += consumed
		line++
		if !oversized {
			ends[line] = offset
			records = append(records, ConversationRecord{Line: line, Raw: append([]byte(nil), data...)})
		}
		if len(records) >= runtimeBatchRecords || offset-batchStart >= runtimeBatchBytes {
			if err := flush(); err != nil {
				return nil, 0, err
			}
		}
	}
	return all, offset, flush()
}

// repriceInvocations prices the calls made outside conversations again.
// Their records are gone, so a bucket is priced as a whole, by its average
// request.
func (s *Server) repriceInvocations(items []string) error {
	s.domainMu.LockFor("token usage")
	defer s.domainMu.Unlock()
	return s.database.db.Update(func(tx *bolt.Tx) error {
		sources := tx.Bucket(bucketProjections).Bucket([]byte(UsageSourcesProjection))
		if sources == nil {
			return nil
		}
		prices := s.database.prices()
		owners := map[string]string{}
		if err := sources.ForEach(func(key, _ []byte) error {
			name := string(key)
			if name == invocationSource("") && len(items) == 0 {
				owners[name] = ""
			} else if item, ok := strings.CutSuffix(strings.TrimPrefix(name, "items/"), "/invocations"); ok && model.ValidID(item) && (len(items) == 0 || slices.Contains(items, item)) {
				owners[name] = item
			}
			return nil
		}); err != nil {
			return err
		}
		for name, item := range owners {
			changes := usageChanges{item: item, source: name}
			if err := eachUsageBucket(tx, name, func(_ []byte, bucket usageBucket) error {
				if bucket.Grain != usageTotal {
					changes.subtract(bucket.Start, bucket.Grain, bucket.UsageDimensions, bucket.Counters)
					changes.add(bucket.Start, bucket.Grain, bucket.UsageDimensions, priced(bucket.Counters, prices, bucket.UsageDimensions, time.Unix(bucket.Start, 0)))
				}
				return nil
			}); err != nil {
				return err
			}
			if err := changes.apply(tx); err != nil {
				return err
			}
		}
		return nil
	})
}
