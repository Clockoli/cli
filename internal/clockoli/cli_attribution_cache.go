package clockoli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/privatefs"
	"github.com/gofrs/flock"
)

const (
	attributionCacheMaintenanceInterval       = 6 * time.Hour
	attributionCacheMaxBytes            int64 = 512 << 20
	attributionCacheMaxEntries                = 512
	attributionCacheMaxAge                    = 14 * 24 * time.Hour
	attributionOperationMaxBytes        int64 = 32 << 20
	attributionOperationMaxEntries            = 8192
	attributionOperationMaxAge                = 30 * 24 * time.Hour
)

func cacheMaintenanceDue(stamp int64, now time.Time) bool {
	return stamp <= 0 || now.UnixMilli() < stamp || now.Sub(time.UnixMilli(stamp)) >= attributionCacheMaintenanceInterval
}

var attributionCacheWorkspaceRE = regexp.MustCompile(`^[0-9a-f]{32}(-[1-9][0-9]*)?$`)
var attributionOperationFileRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-[0-9]+\.json$`)
var attributionResourceMarkerRE = regexp.MustCompile(`^spans-[0-9a-f]{64}\.json$`)

// Use the same lock for explicit legacy preparation and cache maintenance.
// The automatic session engine has its own outer sync lock and does not
// need legacy workspaces to recover a semantic result.
func lockAttributionCache(path string) (*flock.Flock, error) {
	name := filepath.Join(path, ".cache.lock")
	if info, err := os.Lstat(name); err == nil && (!info.Mode().IsRegular() || privatefs.Perm(name, info)&0077 != 0) ||
		err != nil && !os.IsNotExist(err) {
		return nil, errors.New("unsafe attribution cache lock")
	}
	lock := flock.New(name, flock.SetPermissions(0600))
	if ok, err := lock.TryLock(); err != nil || !ok {
		return nil, errors.New("attribution cache busy")
	}
	return lock, nil
}

// Direct port-infer can read a legacy workspace without entering the full
// attribution run. Coordinate only in the app-owned cache; caller-managed
// preparation paths are not candidates for automatic eviction.
func managedPreparedCache(prepared string) string {
	consent, err := attributionConsentPath()
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(prepared)
	if err != nil {
		return ""
	}
	workspace := filepath.Dir(resolved)
	if filepath.Base(resolved) != "port" || !attributionCacheWorkspaceRE.MatchString(filepath.Base(workspace)) {
		return ""
	}
	cache := filepath.Dir(workspace)
	managed, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(consent), "cache"))
	if err != nil {
		return ""
	}
	if cache == managed || cache == filepath.Join(managed, "generic-v1") {
		return cache
	}
	return ""
}

type attributionCacheEntry struct {
	name  string
	at    time.Time
	bytes int64
	files []string
	dirs  []string
}

type attributionCacheLimits struct {
	bytes   int64
	entries int
	age     time.Duration
}

func pruneAttributionArtifacts(root string, now time.Time) error {
	var failures []error
	for _, path := range []string{filepath.Join(root, "cache"), filepath.Join(root, "cache", "generic-v1")} {
		if err := pruneAttributionWorkspaces(path, now, attributionCacheLimits{attributionCacheMaxBytes, attributionCacheMaxEntries, attributionCacheMaxAge}); err != nil {
			failures = append(failures, err)
		}
	}
	today := now.Format("2006-01-02") + "-"
	if err := pruneAttributionFiles(filepath.Join(root, "operations"), now,
		attributionCacheLimits{attributionOperationMaxBytes, attributionOperationMaxEntries, attributionOperationMaxAge},
		func(name string) bool {
			return attributionOperationFileRE.MatchString(name) && !strings.HasPrefix(name, today)
		}); err != nil {
		failures = append(failures, err)
	}
	if err := pruneAttributionFiles(filepath.Join(root, "strategy-d-map"), now,
		attributionCacheLimits{16 << 20, 4096, 30 * 24 * time.Hour}, attributionResourceMarkerRE.MatchString); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// Only known disposable preparation artifacts are eligible. An unknown file,
// a receipt or an in-flight inference marker protects its entire workspace.
var attributionDisposableArtifact = map[string]bool{
	"manifest.json": true, "complete.json": true,
	"port/activity.sqlite": true, "port/index.sqlite": true, "port/titles.sqlite": true, "port/segments.sqlite": true,
	"port/batch/retrieval-frozen-v2.json": true, "port/batch/preflight-trace-v4.json": true,
	"port/batch/provider-input-draft-v4.json": true, "port/batch/provider-wire-stdin.txt": true,
}

func pruneAttributionWorkspaces(path string, now time.Time, limits attributionCacheLimits) error {
	root, err := openAttributionCacheRoot(path)
	if err != nil || root == nil {
		return err
	}
	defer root.Close()
	lock, err := lockAttributionCache(path)
	if err != nil {
		return err
	}
	defer lock.Close()

	protected := map[string]bool{}
	for _, name := range []string{".incremental-index-v1", ".incremental-batches-v1"} {
		info, err := root.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.IsDir() || privatefs.Perm(filepath.Join(path, name), info)&0077 != 0 {
			return errors.New("unsafe attribution receipt index")
		}
		entries, err := fs.ReadDir(root.FS(), name)
		if err != nil {
			return err
		}
		for _, item := range entries {
			key := item.Name()
			if name == ".incremental-index-v1" {
				key = strings.TrimSuffix(key, ".json")
			}
			protected[key] = true
		}
	}
	dirs, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var entries []attributionCacheEntry
	for _, dir := range dirs {
		if !dir.IsDir() || protected[dir.Name()] || !attributionCacheWorkspaceRE.MatchString(dir.Name()) {
			continue
		}
		if entry, ok := disposableAttributionWorkspace(root, dir.Name()); ok && !entry.at.After(now) {
			entries = append(entries, entry)
		}
	}
	return evictAttributionArtifacts(root, now, limits, entries)
}

func disposableAttributionWorkspace(root *os.Root, name string) (attributionCacheEntry, bool) {
	entry := attributionCacheEntry{name: name}
	unknown := errors.New("unrecognized attribution workspace artifact")
	err := fs.WalkDir(root.FS(), name, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil || privatefs.Perm(filepath.Join(root.Name(), path), info)&0077 != 0 {
			return unknown
		}
		rel := strings.TrimPrefix(path, name+"/")
		if d.IsDir() {
			if path != name && rel != "port" && rel != "port/batch" {
				return unknown
			}
			entry.dirs = append(entry.dirs, path)
		} else if info.Mode().IsRegular() && attributionDisposableArtifact[rel] {
			entry.files = append(entry.files, path)
		} else {
			return unknown
		}
		entry.bytes += attributionCacheFootprint(info.Size())
		if info.ModTime().After(entry.at) {
			entry.at = info.ModTime()
		}
		return nil
	})
	return entry, err == nil
}

func openAttributionCacheRoot(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.IsDir() || !privateDirectory(path) {
		return nil, errors.New("unsafe attribution cache directory")
	}
	return os.OpenRoot(path)
}

func attributionCacheFootprint(size int64) int64 {
	// Count small files and directories too. There is no portable allocated-
	// block stat, so round each entry up to a nominal 4 KiB filesystem block.
	return max(4096, (size+4095)&^4095)
}

func pruneAttributionFiles(path string, now time.Time, limits attributionCacheLimits, disposable func(string) bool) error {
	root, err := openAttributionCacheRoot(path)
	if err != nil || root == nil {
		return err
	}
	defer root.Close()
	files, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var entries []attributionCacheEntry
	for _, file := range files {
		name := file.Name()
		if !disposable(name) {
			continue
		}
		info, err := file.Info()
		if err != nil || !info.Mode().IsRegular() || privatefs.Perm(filepath.Join(path, name), info) != 0600 || info.ModTime().After(now) {
			continue
		}
		entries = append(entries, attributionCacheEntry{name: name, at: info.ModTime(), bytes: attributionCacheFootprint(info.Size()), files: []string{name}})
	}
	return evictAttributionArtifacts(root, now, limits, entries)
}

func evictAttributionArtifacts(root *os.Root, now time.Time, limits attributionCacheLimits, entries []attributionCacheEntry) error {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].at.Equal(entries[j].at) {
			return entries[i].name < entries[j].name
		}
		return entries[i].at.Before(entries[j].at)
	})
	remain := len(entries)
	var bytes int64
	for _, entry := range entries {
		bytes += entry.bytes
	}
	for _, entry := range entries {
		if now.Sub(entry.at) <= limits.age && bytes <= limits.bytes && remain <= limits.entries {
			break
		}
		// Remove only the enumerated files, then empty directories. Never
		// recursively unlink an unexpected new file.
		for _, file := range entry.files {
			if err := root.Remove(file); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		for i := len(entry.dirs) - 1; i >= 0; i-- {
			if err := root.Remove(entry.dirs[i]); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		bytes -= entry.bytes
		remain--
	}
	return nil
}
