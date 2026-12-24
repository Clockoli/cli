package ai

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
)

const hermesDiscoveryEntryLimit = 4096

// HermesMainFileIdentity derives the transient physical identity from a held
// main file handle; unsupported platforms fail closed rather than use a path.
func HermesMainFileIdentity(f *os.File, info os.FileInfo) (string, error) {
	return clockoliJSONLFileID(f, info)
}

// LocalHermesSQLiteSources returns a complete bounded inventory for reconciliation.
// Paths are transient read targets, never persisted in activity records or reports.
// An unstable or unreadable inventory is an error, never an empty inventory.
func LocalHermesSQLiteSources(ctx context.Context) ([]LocalActivitySource, error) {
	home, err := aiUserHome(ctx)
	if err != nil {
		return nil, errors.New("Hermes SQLite source discovery failed")
	}
	return localHermesSQLiteSourcesWithStat(ctx, envOrDefault("HERMES_HOME", filepath.Join(home, ".hermes")), os.Stat)
}

// Injected stat allows deterministic failures and rename/retarget races in tests.
func localHermesSQLiteSourcesWithStat(ctx context.Context, root string, stat func(string) (os.FileInfo, error)) ([]LocalActivitySource, error) {
	failed := errors.New("Hermes SQLite source discovery failed")
	if stat == nil || ctx.Err() != nil {
		return nil, failed
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, failed
	}
	type directory struct {
		alias, canonical string
		info             os.FileInfo
		entries          map[string]os.FileMode
	}
	type candidate struct {
		alias, canonical, identity string
		info                       os.FileInfo
	}
	var dirs []directory
	var candidates []candidate
	seen := make(map[string]bool)
	count := 0
	// ENOENT below a dangling ancestor symlink is not genuine absence.
	absent := func(path string) bool {
		parent := filepath.Dir(path)
		for {
			_, e := os.Lstat(parent)
			if e == nil {
				break
			}
			if !errors.Is(e, os.ErrNotExist) || parent == filepath.Dir(parent) {
				return false
			}
			parent = filepath.Dir(parent)
		}
		_, e := filepath.EvalSymlinks(parent)
		return e == nil
	}
	same := func(a, b os.FileInfo) bool {
		return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
	}
	// Every configured directory, including absent ones, is retained for final
	// revalidation. Read via an opened handle to detect replacement during walks.
	scan := func(alias string) (directory, error) {
		d := directory{alias: alias}
		if ctx.Err() != nil {
			return d, failed
		}
		_, e := os.Lstat(alias)
		if errors.Is(e, os.ErrNotExist) && absent(alias) {
			dirs = append(dirs, d)
			return d, nil
		}
		if e != nil {
			return d, failed
		}
		canonical, e := filepath.EvalSymlinks(alias)
		if e != nil {
			return d, failed
		}
		info, e := stat(canonical)
		if e != nil || info == nil || !info.IsDir() {
			return d, failed
		}
		f, e := os.Open(canonical)
		if e != nil {
			return d, failed
		}
		defer f.Close()
		opened, e := f.Stat()
		if e != nil || !same(info, opened) {
			return d, failed
		}
		current, e := os.Stat(canonical)
		if e != nil || !same(opened, current) {
			return d, failed
		}
		resolved, e := filepath.EvalSymlinks(alias)
		if e != nil || resolved != canonical {
			return d, failed
		}
		entries := make(map[string]os.FileMode)
		for {
			if ctx.Err() != nil {
				return d, failed
			}
			batch, readErr := f.ReadDir(256)
			for _, entry := range batch {
				count++
				if count > hermesDiscoveryEntryLimit || ctx.Err() != nil {
					return d, failed
				}
				entries[entry.Name()] = entry.Type()
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return d, failed
			}
		}
		finished, e := f.Stat()
		if e != nil || !same(opened, finished) {
			return d, failed
		}
		current, e = os.Stat(canonical)
		if e != nil || !same(opened, current) {
			return d, failed
		}
		resolved, e = filepath.EvalSymlinks(alias)
		if e != nil || resolved != canonical {
			return d, failed
		}
		d.canonical = canonical
		d.info = opened
		d.entries = entries
		dirs = append(dirs, d)
		return d, nil
	}
	// Keep absent candidates too: a newly appearing state.db after the scan
	// must not silently become an untracked source.
	checkCandidate := func(alias string) error {
		if ctx.Err() != nil {
			return failed
		}
		_, e := os.Lstat(alias)
		if errors.Is(e, os.ErrNotExist) && absent(alias) {
			candidates = append(candidates, candidate{alias: alias})
			return nil
		}
		if e != nil {
			return failed
		}
		canonical, e := filepath.EvalSymlinks(alias)
		if e != nil {
			return failed
		}
		info, e := stat(alias)
		if e != nil || info == nil || !info.Mode().IsRegular() {
			return failed
		}
		target, e := stat(canonical)
		if e != nil || target == nil || !target.Mode().IsRegular() || !os.SameFile(info, target) {
			return failed
		}
		resolved, e := filepath.EvalSymlinks(alias)
		if e != nil || resolved != canonical {
			return failed
		}
		// Distinct canonical paths can hard-link the same main database while
		// their path-specific WAL sidecars differ. Never treat those as either
		// independent sources or one deduplicated source.
		for _, prior := range candidates {
			if prior.info != nil && prior.canonical != canonical && os.SameFile(prior.info, target) {
				return failed
			}
		}
		openedFile, e := os.Open(canonical)
		if e != nil {
			return failed
		}
		openedInfo, e := openedFile.Stat()
		identity := ""
		if e == nil && os.SameFile(target, openedInfo) {
			identity, e = clockoliJSONLFileID(openedFile, openedInfo)
		}
		_ = openedFile.Close()
		if e != nil || identity == "" || openedInfo == nil || !os.SameFile(target, openedInfo) {
			return failed
		}
		candidates = append(candidates, candidate{alias, canonical, identity, target})
		seen[canonical] = true
		return nil
	}
	base, e := scan(absolute)
	if e != nil {
		return nil, failed
	}
	if base.info == nil { // absent configured root still needs final validation
		if _, e := os.Lstat(absolute); !errors.Is(e, os.ErrNotExist) || !absent(absolute) {
			return nil, failed
		}
		return []LocalActivitySource{}, nil
	}
	if e = checkCandidate(filepath.Join(absolute, "state.db")); e != nil {
		return nil, failed
	}
	profileRoot, e := scan(filepath.Join(absolute, "profiles"))
	if e != nil {
		return nil, failed
	}
	if profileRoot.info != nil {
		names := make([]string, 0, len(profileRoot.entries))
		for name := range profileRoot.entries {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			mode := profileRoot.entries[name]
			if mode&os.ModeSymlink == 0 && !mode.IsDir() {
				continue
			}
			alias := filepath.Join(profileRoot.alias, name)
			profile, e := scan(alias)
			if e != nil || profile.info == nil {
				return nil, failed
			}
			if e = checkCandidate(filepath.Join(alias, "state.db")); e != nil {
				return nil, failed
			}
		}
	}
	// Re-enumerate names and types, not only size/mtime: a removed and added
	// profile may restore directory timestamps. Repeat once after candidate
	// validation so a one-shot late mutation of an earlier directory or alias
	// cannot leave the inventory accepted. This is bounded, not an atomic
	// filesystem snapshot: mutation after the final check remains possible.
	for pass := 0; pass < 2; pass++ {
		finalCount := 0
		for _, d := range dirs {
			if ctx.Err() != nil {
				return nil, failed
			}
			if d.info == nil {
				if _, e := os.Lstat(d.alias); !errors.Is(e, os.ErrNotExist) || !absent(d.alias) {
					return nil, failed
				}
				continue
			}
			resolved, e := filepath.EvalSymlinks(d.alias)
			if e != nil || resolved != d.canonical {
				return nil, failed
			}
			current, e := os.Stat(d.canonical)
			if e != nil || !same(d.info, current) {
				return nil, failed
			}
			f, e := os.Open(d.canonical)
			if e != nil {
				return nil, failed
			}
			opened, e := f.Stat()
			if e != nil || !same(d.info, opened) {
				_ = f.Close()
				return nil, failed
			}
			matched := 0
			for {
				if ctx.Err() != nil {
					_ = f.Close()
					return nil, failed
				}
				batch, readErr := f.ReadDir(256)
				for _, entry := range batch {
					finalCount++
					kind, ok := d.entries[entry.Name()]
					if finalCount > hermesDiscoveryEntryLimit || !ok || kind != entry.Type() {
						_ = f.Close()
						return nil, failed
					}
					matched++
				}
				if readErr == io.EOF {
					break
				}
				if readErr != nil {
					_ = f.Close()
					return nil, failed
				}
			}
			finished, e := f.Stat()
			if e != nil || !same(d.info, finished) || matched != len(d.entries) {
				_ = f.Close()
				return nil, failed
			}
			current, e = os.Stat(d.canonical)
			if e != nil || !same(d.info, current) {
				_ = f.Close()
				return nil, failed
			}
			resolved, e = filepath.EvalSymlinks(d.alias)
			closeErr := f.Close()
			if e != nil || resolved != d.canonical || closeErr != nil {
				return nil, failed
			}
		}
		for _, c := range candidates {
			if ctx.Err() != nil {
				return nil, failed
			}
			if c.info == nil {
				if _, e := os.Lstat(c.alias); !errors.Is(e, os.ErrNotExist) || !absent(c.alias) {
					return nil, failed
				}
				continue
			}
			info, e := stat(c.canonical)
			if e != nil || info == nil || !info.Mode().IsRegular() || !os.SameFile(c.info, info) {
				return nil, failed
			}
			aliasInfo, e := stat(c.alias)
			if e != nil || aliasInfo == nil || !aliasInfo.Mode().IsRegular() || !os.SameFile(info, aliasInfo) {
				return nil, failed
			}
			resolved, e := filepath.EvalSymlinks(c.alias)
			if e != nil || resolved != c.canonical {
				return nil, failed
			}
		}
	}
	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	sources := make([]LocalActivitySource, 0, len(paths))
	for _, path := range paths {
		for _, c := range candidates {
			if c.canonical == path {
				sources = append(sources, LocalActivitySource{Harness: "hermes", Type: "sqlite", Path: path, FileIdentity: c.identity})
				break
			}
		}
	}
	return sources, nil
}
