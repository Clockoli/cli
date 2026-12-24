package activitycollect

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// A window is reusable only on filesystems providing a non-mtime change
// counter. SQLite readers update the shared lock index, never the WAL frames.
func windowVersion(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, id string, start, end time.Time) string {
	c, ok, err := store.Cursor(ctx, id)
	if err != nil || !ok || c.Status != "complete" || c.Offset != c.SourceSize || c.SourceIdentity != SQLiteWindowIdentity(store, source.Harness, id, start, end) {
		return ""
	}
	if _, staged, err := store.Stage(ctx, id); err != nil || staged {
		return ""
	}
	parts := []string{id, c.SourceIdentity, c.Fingerprint, strconv.FormatInt(c.Generation, 10)}
	if source.Harness == "hermes" {
		// Revalidate native billing coverage once after upgrading the collector.
		parts = append(parts, "session-usage-v1", "background-tool-v1")
	}
	for _, suffix := range []string{"", "-wal", "-journal"} {
		path := source.Path + suffix
		fi, e := os.Lstat(path)
		if suffix != "" && os.IsNotExist(e) {
			parts = append(parts, "absent")
			continue
		}
		if e != nil || !fi.Mode().IsRegular() {
			return ""
		}
		v, ok := fileVersion(store, path)
		if !ok {
			return ""
		}
		parts = append(parts, v)
	}
	if source.Harness == "hermes" {
		links, e := store.LinkedRequests(ctx, id, c.Generation, start.UnixMilli(), end.UnixMilli())
		if e != nil {
			return ""
		}
		keys := make([]string, 0, len(links))
		for ev, session := range links {
			keys = append(keys, ev+session)
		}
		sort.Strings(keys)
		parts = append(parts, keys...)
		if len(links) > 0 {
			// The native terminal result can appear without a SQLite change.
			processes := filepath.Join(filepath.Dir(source.Path), "logs", "process-results")
			entries, err := os.ReadDir(processes)
			if err != nil && !os.IsNotExist(err) || len(entries) > 128 {
				return ""
			}
			for _, entry := range entries {
				if !strings.HasPrefix(entry.Name(), "proc_") || !strings.HasSuffix(entry.Name(), ".json") || !entry.Type().IsRegular() {
					continue
				}
				version, ok := fileVersion(store, filepath.Join(processes, entry.Name()))
				if !ok {
					return ""
				}
				parts = append(parts, entry.Name(), version)
			}
			// Delegation duration can appear independently of SQLite. Check only
			// shallow file metadata, never the contents of unrelated transcripts.
			root := filepath.Dir(source.Path)
			for _, dir := range []string{"cache", "delegation", "live"} {
				root = filepath.Join(root, dir)
				fi, e := os.Lstat(root)
				if os.IsNotExist(e) {
					return store.ScopedID("sqlite-window-v1", append(parts, "absent")...)
				}
				if e != nil || !fi.IsDir() {
					return ""
				}
			}
			dirs, e := os.ReadDir(root)
			if e != nil || len(dirs) > 8192 {
				return ""
			}
			for _, dir := range dirs {
				if ctx.Err() != nil {
					return ""
				}
				if !dir.IsDir() {
					continue
				}
				base := filepath.Join(root, dir.Name())
				files, e := os.ReadDir(base)
				if e != nil {
					return ""
				}
				for _, file := range files {
					if !strings.HasPrefix(file.Name(), "task-") || !strings.HasSuffix(file.Name(), ".log") {
						continue
					}
					if !file.Type().IsRegular() || len(parts) > 32768 {
						return ""
					}
					version, ok := fileVersion(store, filepath.Join(base, file.Name()))
					if !ok {
						return ""
					}
					parts = append(parts, dir.Name(), file.Name(), version)
				}
			}
		}
	}
	return store.ScopedID("sqlite-window-v1", parts...)
}

func collectVerifiedWindow(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, id string, start, end time.Time, read func() (Outcome, error)) (Outcome, error) {
	before := windowVersion(ctx, store, source, id, start, end)
	if before != "" {
		if c, ok, e := store.Cursor(ctx, id); ok && e == nil {
			if hit, e := store.VerifiedSourceVersion(ctx, id, c, before); e == nil && hit && windowVersion(ctx, store, source, id, start, end) == before {
				return Outcome{Status: "complete"}, nil
			}
		}
	}
	out, err := read()
	if err == nil && out.Status == "complete" && before != "" {
		if c, ok, e := store.Cursor(ctx, id); ok && e == nil && windowVersion(ctx, store, source, id, start, end) == before {
			// This is an optional acceleration hint. A failed write costs one scan.
			_ = store.RecordVerifiedSourceVersion(ctx, id, c, before)
		}
	}
	return out, err
}
