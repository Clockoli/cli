//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	openCodeSQLiteDiscoveryEntryLimit = 4096
	openCodeSQLiteDiscoveryRootLimit  = 16
)

// LocalOpenCodeSQLiteSources discovers complete SQLite source targets for a
// future full-snapshot reconciliation. It reads directory metadata only, never
// database bytes. Paths are transient; callers must not serialize them.
func LocalOpenCodeSQLiteSources(ctx context.Context) ([]LocalActivitySource, error) {
	roots, err := openCodeDataRoots(ctx)
	if err != nil {
		return nil, errors.New("OpenCode SQLite source discovery failed")
	}
	prefix := os.Getenv("OPENCODE_DB_PREFIX")
	if prefix == "" {
		prefix = "opencode"
	}
	return localOpenCodeSQLiteSourcesFromRoots(ctx, roots, prefix)
}

func localOpenCodeSQLiteSourcesFromRoots(ctx context.Context, roots []string, prefix string) ([]LocalActivitySource, error) {
	return localOpenCodeSQLiteSourcesWithStat(ctx, roots, prefix, os.Stat)
}

// The stat boundary permits deterministic error tests without changing process
// permissions or depending on a race with the filesystem.
func localOpenCodeSQLiteSourcesWithStat(ctx context.Context, roots []string, prefix string, stat func(string) (os.FileInfo, error)) ([]LocalActivitySource, error) {
	failed := errors.New("OpenCode SQLite source discovery failed")
	if len(prefix) == 0 || len(prefix) > 256 || prefix == "." || prefix == ".." || len(roots) > openCodeSQLiteDiscoveryRootLimit || stat == nil {
		return nil, failed
	}
	for _, r := range prefix {
		if r < 32 || r == 127 || r == '/' || r == '\\' {
			return nil, failed
		}
	}
	seen := make(map[string]bool)
	// Keep every alias (including duplicates) until the full bounded scan ends:
	// an alias can retarget after its own directory was enumerated.
	type candidateIdentity struct {
		alias, canonical string
		info             os.FileInfo
	}
	type rootIdentity struct {
		alias, canonical string
		info             os.FileInfo            // metadata of the opened directory, nil for an absent root
		entries          map[string]os.FileMode // complete bounded name/type snapshot
	}
	candidates := make([]candidateIdentity, 0)
	scannedRoots := make([]rootIdentity, 0, len(roots))
	// ENOENT from a descendant of a dangling symlink is not an absent root.
	genuinelyAbsent := func(absolute string) bool {
		parent := filepath.Dir(absolute)
		for {
			_, err := os.Lstat(parent)
			if err == nil {
				break
			}
			if !errors.Is(err, os.ErrNotExist) || parent == filepath.Dir(parent) {
				return false
			}
			parent = filepath.Dir(parent)
		}
		_, err := filepath.EvalSymlinks(parent)
		return err == nil
	}
	count := 0
	for _, root := range roots {
		if ctx.Err() != nil {
			return nil, failed
		}
		info, err := os.Lstat(root)
		if errors.Is(err, os.ErrNotExist) {
			// ENOENT also occurs when an ancestor is a dangling symlink.
			absolute, absErr := filepath.Abs(root)
			if absErr != nil {
				return nil, failed
			}
			if !genuinelyAbsent(absolute) {
				return nil, failed
			}
			scannedRoots = append(scannedRoots, rootIdentity{alias: absolute})
			continue // only a genuinely absent root is unavailable
		}
		if err != nil {
			return nil, failed
		}
		// A dangling root alias is not equivalent to an absent configured root.
		absolute, err := filepath.Abs(root)
		if err != nil {
			return nil, failed
		}
		canonicalRoot, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			return nil, failed
		}
		info, err = stat(canonicalRoot)
		if err != nil || !info.IsDir() {
			return nil, failed
		}
		dir, err := os.Open(canonicalRoot)
		if err != nil {
			return nil, failed
		}
		opened, err := dir.Stat()
		if err != nil || !os.SameFile(info, opened) || info.Size() != opened.Size() || !info.ModTime().Equal(opened.ModTime()) {
			_ = dir.Close()
			return nil, failed
		}
		before, err := os.Stat(canonicalRoot)
		if err != nil || !os.SameFile(opened, before) || opened.Size() != before.Size() || !opened.ModTime().Equal(before.ModTime()) {
			_ = dir.Close()
			return nil, failed
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil || resolved != canonicalRoot {
			_ = dir.Close()
			return nil, failed
		}
		rootEntries := make(map[string]os.FileMode)
		for {
			if ctx.Err() != nil {
				_ = dir.Close()
				return nil, failed
			}
			entries, readErr := dir.ReadDir(256)
			for _, entry := range entries {
				count++
				if count > openCodeSQLiteDiscoveryEntryLimit || ctx.Err() != nil {
					_ = dir.Close()
					return nil, failed
				}
				name := entry.Name()
				rootEntries[name] = entry.Type()
				if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".db") {
					continue
				}
				candidate := filepath.Join(canonicalRoot, name)
				info, err := stat(candidate)
				if err != nil || info == nil || !info.Mode().IsRegular() {
					_ = dir.Close()
					return nil, failed
				}
				canonical, err := filepath.EvalSymlinks(candidate)
				if err != nil {
					_ = dir.Close()
					return nil, failed
				}
				targetInfo, err := stat(canonical)
				if err != nil || targetInfo == nil || !targetInfo.Mode().IsRegular() || !os.SameFile(info, targetInfo) {
					_ = dir.Close()
					return nil, failed
				}
				// In particular, the injected stat may retarget a symlink
				// after returning metadata for the old canonical target.
				resolvedCandidate, err := filepath.EvalSymlinks(candidate)
				if err != nil || resolvedCandidate != canonical {
					_ = dir.Close()
					return nil, failed
				}
				candidates = append(candidates, candidateIdentity{candidate, canonical, targetInfo})
				seen[canonical] = true
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				_ = dir.Close()
				return nil, failed
			}
		}
		finished, err := dir.Stat()
		if err != nil || !os.SameFile(opened, finished) || opened.Size() != finished.Size() || !opened.ModTime().Equal(finished.ModTime()) {
			_ = dir.Close()
			return nil, failed
		}
		current, err := os.Stat(canonicalRoot)
		if err != nil || !os.SameFile(opened, current) || opened.Size() != current.Size() || !opened.ModTime().Equal(current.ModTime()) {
			_ = dir.Close()
			return nil, failed
		}
		resolved, err = filepath.EvalSymlinks(absolute)
		if err != nil || resolved != canonicalRoot {
			_ = dir.Close()
			return nil, failed
		}
		if dir.Close() != nil {
			return nil, failed
		}
		scannedRoots = append(scannedRoots, rootIdentity{absolute, canonicalRoot, opened, rootEntries})
	}
	// An earlier root can change while a later root is enumerated, even when
	// neither directory contained a matching candidate during its own scan.
	// Directory size/mtime can be restored after a rename, so compare the full
	// bounded entry name/type set as well as physical directory identity.
	// This validation is not an atomic filesystem snapshot: changes after the
	// final checks can still occur before the caller uses these paths.
	finalCount := 0
	for _, root := range scannedRoots {
		if ctx.Err() != nil {
			return nil, failed
		}
		if root.info == nil {
			if _, err := os.Lstat(root.alias); !errors.Is(err, os.ErrNotExist) || !genuinelyAbsent(root.alias) {
				return nil, failed
			}
			continue
		}
		current, err := os.Stat(root.canonical)
		if err != nil || !current.IsDir() || !os.SameFile(root.info, current) || root.info.Size() != current.Size() || !root.info.ModTime().Equal(current.ModTime()) {
			return nil, failed
		}
		resolved, err := filepath.EvalSymlinks(root.alias)
		if err != nil || resolved != root.canonical {
			return nil, failed
		}
		dir, err := os.Open(root.canonical)
		if err != nil {
			return nil, failed
		}
		opened, err := dir.Stat()
		if err != nil || !os.SameFile(root.info, opened) || root.info.Size() != opened.Size() || !root.info.ModTime().Equal(opened.ModTime()) {
			_ = dir.Close()
			return nil, failed
		}
		matched := 0
		for {
			if ctx.Err() != nil {
				_ = dir.Close()
				return nil, failed
			}
			entries, readErr := dir.ReadDir(256)
			for _, entry := range entries {
				finalCount++
				kind, exists := root.entries[entry.Name()]
				if finalCount > openCodeSQLiteDiscoveryEntryLimit || !exists || kind != entry.Type() || ctx.Err() != nil {
					_ = dir.Close()
					return nil, failed
				}
				matched++
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				_ = dir.Close()
				return nil, failed
			}
		}
		finished, err := dir.Stat()
		if err != nil || !os.SameFile(root.info, finished) || root.info.Size() != finished.Size() || !root.info.ModTime().Equal(finished.ModTime()) || matched != len(root.entries) {
			_ = dir.Close()
			return nil, failed
		}
		current, err = os.Stat(root.canonical)
		if err != nil || !os.SameFile(root.info, current) || root.info.Size() != current.Size() || !root.info.ModTime().Equal(current.ModTime()) {
			_ = dir.Close()
			return nil, failed
		}
		resolved, err = filepath.EvalSymlinks(root.alias)
		if err != nil || resolved != root.canonical {
			_ = dir.Close()
			return nil, failed
		}
		if dir.Close() != nil {
			return nil, failed
		}
	}
	// Validate all aliases again after the last root: root metadata cannot
	// establish that a symlink inside an earlier root still names its target.
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return nil, failed
		}
		info, err := os.Stat(candidate.canonical)
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(candidate.info, info) {
			return nil, failed
		}
		aliasInfo, err := os.Stat(candidate.alias)
		if err != nil || !aliasInfo.Mode().IsRegular() || !os.SameFile(info, aliasInfo) {
			return nil, failed
		}
		resolved, err := filepath.EvalSymlinks(candidate.alias)
		if err != nil || resolved != candidate.canonical {
			return nil, failed
		}
	}
	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	sources := make([]LocalActivitySource, 0, len(paths))
	for _, path := range paths {
		sources = append(sources, LocalActivitySource{Harness: "opencode", Type: "sqlite", Path: path})
	}
	return sources, nil
}
