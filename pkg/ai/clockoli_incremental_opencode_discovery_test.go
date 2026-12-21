//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func openCodeDBFixture(t *testing.T, path string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("not a database; discovery must not read bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func TestLocalOpenCodeSQLiteSourcesCompleteCanonicalAndPrivate(t *testing.T) {
	root := t.TempDir()
	a := openCodeDBFixture(t, filepath.Join(root, "opencode.db"))
	b := openCodeDBFixture(t, filepath.Join(root, "opencode-2.db"))
	if err := os.WriteFile(filepath.Join(root, "other.db"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "opencode.db-wal"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "other-dir.db"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, filepath.Join(root, "opencode-alias.db")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "root-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	want := []string{a, b}
	sort.Strings(want)
	for _, roots := range [][]string{{root}, {alias, root, alias}, {root, alias}} {
		got, err := localOpenCodeSQLiteSourcesFromRoots(context.Background(), roots, "opencode")
		if err != nil || len(got) != 2 || got[0] != (LocalActivitySource{Harness: "opencode", Type: "sqlite", Path: want[0]}) || got[1] != (LocalActivitySource{Harness: "opencode", Type: "sqlite", Path: want[1]}) {
			t.Fatalf("sources: %+v, %v", got, err)
		}
		encoded, err := json.Marshal(got)
		if err != nil || strings.Contains(string(encoded), root) || strings.Contains(string(encoded), alias) || strings.Contains(string(encoded), a) {
			t.Fatalf("private path serialized: %s, %v", encoded, err)
		}
	}
	for _, missing := range []string{filepath.Join(root, "missing", "nested"), filepath.Join(alias, "missing", "nested")} {
		empty, err := localOpenCodeSQLiteSourcesFromRoots(context.Background(), []string{missing}, "opencode")
		if err != nil || len(empty) != 0 {
			t.Fatalf("missing root: %+v %v", empty, err)
		}
	}
}

func TestLocalOpenCodeSQLiteSourcesLiteralPrefixAndConfiguredRoot(t *testing.T) {
	root := t.TempDir()
	path := openCodeDBFixture(t, filepath.Join(root, "a[1].db"))
	openCodeDBFixture(t, filepath.Join(root, "a1.db"))
	t.Setenv("OPENCODE_DATA_DIR", root)
	t.Setenv("OPENCODE_DB_PREFIX", "a[1]")
	got, err := LocalOpenCodeSQLiteSources(context.Background())
	if err != nil || len(got) != 1 || got[0].Path != path {
		t.Fatalf("literal prefix: %+v %v", got, err)
	}
}

func TestLocalOpenCodeSQLiteSourcesRetargetedRootAlias(t *testing.T) {
	for _, trigger := range []string{"after-resolution", "during-enumeration"} {
		t.Run(trigger, func(t *testing.T) {
			root := t.TempDir()
			valid := openCodeDBFixture(t, filepath.Join(root, "opencode.db"))
			other := t.TempDir()
			alias := filepath.Join(t.TempDir(), "root-alias")
			if err := os.Symlink(root, alias); err != nil {
				t.Fatal(err)
			}
			canonicalRoot, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			retargeted := false
			stat := func(path string) (os.FileInfo, error) {
				info, err := os.Stat(path)
				if err != nil {
					return info, err
				}
				if !retargeted && (trigger == "after-resolution" && path == canonicalRoot || trigger == "during-enumeration" && path == valid) {
					retargeted = true
					if err := os.Rename(alias, alias+"-old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(other, alias); err != nil {
						t.Fatal(err)
					}
				}
				return info, nil
			}
			got, err := localOpenCodeSQLiteSourcesWithStat(context.Background(), []string{alias}, "opencode", stat)
			if !retargeted || got != nil || err == nil || err.Error() != "OpenCode SQLite source discovery failed" {
				t.Fatalf("retargeted alias not rejected: triggered=%t sources=%+v error=%v", retargeted, got, err)
			}
		})
	}
}

func TestLocalOpenCodeSQLiteSourcesEarlierRootChangesDuringLaterScan(t *testing.T) {
	for _, scenario := range []string{"alias-retargeted", "empty-root-replaced", "database-added", "absent-root-appears", "absent-root-ancestor-breaks"} {
		t.Run(scenario, func(t *testing.T) {
			first := t.TempDir()
			later := t.TempDir()
			configured := first
			if scenario == "alias-retargeted" {
				configured = filepath.Join(t.TempDir(), "first-alias")
				if err := os.Symlink(first, configured); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "absent-root-appears" {
				configured = filepath.Join(first, "missing")
			}
			if scenario == "absent-root-ancestor-breaks" {
				configured = filepath.Join(first, "parent", "missing")
			}
			canonicalLater, err := filepath.EvalSymlinks(later)
			if err != nil {
				t.Fatal(err)
			}
			changed := false
			stat := func(path string) (os.FileInfo, error) {
				info, err := os.Stat(path)
				if err != nil || path != canonicalLater || changed {
					return info, err
				}
				changed = true
				switch scenario {
				case "alias-retargeted":
					if err := os.Remove(configured); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(t.TempDir(), configured); err != nil {
						t.Fatal(err)
					}
				case "empty-root-replaced":
					if err := os.Rename(first, first+"-old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(first, 0700); err != nil {
						t.Fatal(err)
					}
				case "database-added":
					rootInfo, err := os.Stat(first)
					if err != nil {
						t.Fatal(err)
					}
					openCodeDBFixture(t, filepath.Join(first, "opencode.db"))
					// Make the directory change observable even on coarse-mtime filesystems.
					modified := rootInfo.ModTime().Add(2e9)
					if err := os.Chtimes(first, modified, modified); err != nil {
						t.Fatal(err)
					}
				case "absent-root-appears":
					if err := os.Mkdir(configured, 0700); err != nil {
						t.Fatal(err)
					}
					openCodeDBFixture(t, filepath.Join(configured, "opencode.db"))
				case "absent-root-ancestor-breaks":
					if err := os.Symlink(filepath.Join(first, "gone"), filepath.Dir(configured)); err != nil {
						t.Fatal(err)
					}
				}
				return info, nil
			}
			got, err := localOpenCodeSQLiteSourcesWithStat(context.Background(), []string{configured, later}, "opencode", stat)
			if !changed || got != nil || err == nil || err.Error() != "OpenCode SQLite source discovery failed" {
				t.Fatalf("earlier root change not rejected: changed=%t sources=%+v error=%v", changed, got, err)
			}
		})
	}
}

func TestLocalOpenCodeSQLiteSourcesEarlierRootRenameWithRestoredMetadata(t *testing.T) {
	for _, renamed := range []string{"opencode.db", "unrelated-two.txt"} {
		t.Run(renamed, func(t *testing.T) {
			first := t.TempDir()
			later := t.TempDir()
			original := filepath.Join(first, "unrelated-one.txt")
			openCodeDBFixture(t, original)
			before, err := os.Stat(first)
			if err != nil {
				t.Fatal(err)
			}
			canonicalLater, err := filepath.EvalSymlinks(later)
			if err != nil {
				t.Fatal(err)
			}
			renamedDuringScan := false
			metadataUnchanged := false
			stat := func(path string) (os.FileInfo, error) {
				info, err := os.Stat(path)
				if err != nil || path != canonicalLater || renamedDuringScan {
					return info, err
				}
				renamedDuringScan = true
				if err := os.Rename(original, filepath.Join(first, renamed)); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(first, before.ModTime(), before.ModTime()); err != nil {
					t.Fatal(err)
				}
				after, err := os.Stat(first)
				if err != nil {
					t.Fatal(err)
				}
				metadataUnchanged = os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
				return info, nil
			}
			got, err := localOpenCodeSQLiteSourcesWithStat(context.Background(), []string{first, later}, "opencode", stat)
			if !renamedDuringScan || got != nil || err == nil || err.Error() != "OpenCode SQLite source discovery failed" {
				t.Fatalf("hidden rename not rejected: triggered=%t unchanged metadata=%t sources=%+v error=%v", renamedDuringScan, metadataUnchanged, got, err)
			}
			if !metadataUnchanged {
				t.Log("filesystem did not retain identical directory inode/size/mtime; rename rejection remains required")
			}
		})
	}
}

func TestLocalOpenCodeSQLiteSourcesEarlierRootEntryTypeChanges(t *testing.T) {
	first := t.TempDir()
	later := t.TempDir()
	original := filepath.Join(first, "unrelated.txt")
	openCodeDBFixture(t, original)
	outside := openCodeDBFixture(t, filepath.Join(t.TempDir(), "target.txt"))
	canonicalLater, err := filepath.EvalSymlinks(later)
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	stat := func(path string) (os.FileInfo, error) {
		info, err := os.Stat(path)
		if err != nil || path != canonicalLater || changed {
			return info, err
		}
		changed = true
		before, err := os.Stat(first)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(original); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, original); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(first, before.ModTime(), before.ModTime()); err != nil {
			t.Fatal(err)
		}
		return info, nil
	}
	got, err := localOpenCodeSQLiteSourcesWithStat(context.Background(), []string{first, later}, "opencode", stat)
	if !changed || got != nil || err == nil || err.Error() != "OpenCode SQLite source discovery failed" {
		t.Fatalf("entry type change not rejected: changed=%t sources=%+v error=%v", changed, got, err)
	}
}

func TestLocalOpenCodeSQLiteSourcesRetargetedCandidateAlias(t *testing.T) {
	for _, trigger := range []string{"during-canonical-stat", "after-candidate-processing"} {
		t.Run(trigger, func(t *testing.T) {
			root := t.TempDir()
			outside := t.TempDir()
			oldTarget := openCodeDBFixture(t, filepath.Join(outside, "old.db"))
			newTarget := openCodeDBFixture(t, filepath.Join(outside, "new.db"))
			candidate := filepath.Join(root, "opencode.db")
			if err := os.Symlink(oldTarget, candidate); err != nil {
				t.Fatal(err)
			}
			roots := []string{root}
			later := ""
			if trigger == "after-candidate-processing" {
				// Retarget only after the first root has been fully enumerated.
				var resolveErr error
				later, resolveErr = filepath.EvalSymlinks(t.TempDir())
				if resolveErr != nil {
					t.Fatal(resolveErr)
				}
				roots = append(roots, later)
			}
			rootInfo, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			retargeted := false
			stat := func(path string) (os.FileInfo, error) {
				info, err := os.Stat(path)
				if err != nil {
					return info, err
				}
				if !retargeted && (trigger == "during-canonical-stat" && path == oldTarget || trigger == "after-candidate-processing" && path == later) {
					retargeted = true
					if err := os.Remove(candidate); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(newTarget, candidate); err != nil {
						t.Fatal(err)
					}
					// Preserve the directory checks: only the alias changed.
					if err := os.Chtimes(root, rootInfo.ModTime(), rootInfo.ModTime()); err != nil {
						t.Fatal(err)
					}
				}
				return info, nil
			}
			got, err := localOpenCodeSQLiteSourcesWithStat(context.Background(), roots, "opencode", stat)
			if !retargeted || got != nil || err == nil || err.Error() != "OpenCode SQLite source discovery failed" {
				t.Fatalf("retargeted candidate not rejected: triggered=%t sources=%+v error=%v", retargeted, got, err)
			}
		})
	}
}

func TestLocalOpenCodeSQLiteSourcesCandidateTargetReplacedAtSamePath(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	target := openCodeDBFixture(t, filepath.Join(outside, "target.db"))
	if err := os.Symlink(target, filepath.Join(root, "opencode.db")); err != nil {
		t.Fatal(err)
	}
	replaced := false
	stat := func(path string) (os.FileInfo, error) {
		info, err := os.Stat(path)
		if err != nil || path != target || replaced {
			return info, err
		}
		replaced = true
		if err := os.Rename(target, target+"-old"); err != nil {
			t.Fatal(err)
		}
		openCodeDBFixture(t, target)
		return info, nil // same canonical path, but stale physical target
	}
	got, err := localOpenCodeSQLiteSourcesWithStat(context.Background(), []string{root}, "opencode", stat)
	if !replaced || got != nil || err == nil || err.Error() != "OpenCode SQLite source discovery failed" {
		t.Fatalf("replaced target not rejected: replaced=%t sources=%+v error=%v", replaced, got, err)
	}
}

func TestLocalOpenCodeSQLiteSourcesFailClosed(t *testing.T) {
	for _, scenario := range []string{"root-file", "root-broken-link", "root-broken-ancestor", "root-nondirectory-ancestor", "root-replaced-before-open", "root-replaced-during-enumeration", "candidate-broken-link", "candidate-directory", "candidate-stat-failed", "candidate-reparse-failed", "root-stat-failed", "partial-enumeration", "cancelled", "invalid-prefix", "too-many-entries"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			valid := openCodeDBFixture(t, filepath.Join(root, "opencode.db"))
			roots := []string{root}
			prefix := "opencode"
			stat := os.Stat
			blocked := false
			if scenario == "root-file" {
				roots = append(roots, valid)
			}
			if scenario == "root-broken-link" {
				broken := filepath.Join(root, "missing-root")
				if err := os.Symlink(filepath.Join(root, "gone"), broken); err != nil {
					t.Fatal(err)
				}
				roots = append(roots, broken)
			}
			if scenario == "root-broken-ancestor" {
				broken := filepath.Join(root, "broken-parent")
				if err := os.Symlink(filepath.Join(root, "gone"), broken); err != nil {
					t.Fatal(err)
				}
				roots = append(roots, filepath.Join(broken, "nested", "storage"))
			}
			if scenario == "root-nondirectory-ancestor" {
				blocked := filepath.Join(root, "file-parent")
				if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
				roots = append(roots, filepath.Join(blocked, "nested", "storage"))
			}
			if scenario == "root-replaced-before-open" || scenario == "root-replaced-during-enumeration" {
				canonicalRoot, err := filepath.EvalSymlinks(root)
				if err != nil {
					t.Fatal(err)
				}
				replaced := false
				candidateStats := 0
				stat = func(path string) (os.FileInfo, error) {
					info, err := os.Stat(path)
					if err != nil {
						return info, err
					}
					if path == valid {
						candidateStats++
					}
					trigger := path == canonicalRoot && scenario == "root-replaced-before-open" || candidateStats == 2 && path == valid && scenario == "root-replaced-during-enumeration"
					if trigger && !replaced {
						replaced = true
						if err := os.Rename(root, root+"-old"); err != nil {
							blocked = windowsLockedRename(t, err)
							if !blocked {
								t.Fatal(err)
							}
							return info, nil
						}
						if err := os.Mkdir(root, 0700); err != nil {
							t.Fatal(err)
						}
					}
					return info, nil
				}
			}
			if scenario == "candidate-broken-link" {
				if err := os.Symlink(filepath.Join(root, "gone"), filepath.Join(root, "opencode-missing.db")); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "candidate-directory" {
				if err := os.Mkdir(filepath.Join(root, "opencode-dir.db"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "candidate-stat-failed" {
				stat = func(path string) (os.FileInfo, error) {
					if strings.HasSuffix(path, "opencode.db") {
						return nil, errors.New("private path: " + path)
					}
					return os.Stat(path)
				}
			}
			if scenario == "candidate-reparse-failed" {
				calls := 0
				stat = func(path string) (os.FileInfo, error) {
					if path == valid {
						calls++
						if calls == 2 {
							return nil, errors.New("private reparse path: " + path)
						}
					}
					return os.Stat(path)
				}
			}
			if scenario == "root-stat-failed" {
				canonicalRoot, err := filepath.EvalSymlinks(root)
				if err != nil {
					t.Fatal(err)
				}
				stat = func(path string) (os.FileInfo, error) {
					if path == canonicalRoot {
						return nil, errors.New("private root path: " + path)
					}
					return os.Stat(path)
				}
			}
			if scenario == "partial-enumeration" {
				roots = append(roots, filepath.Join(root, "not-a-directory"))
				if err := os.WriteFile(roots[1], nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			if scenario == "cancelled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if scenario == "invalid-prefix" {
				prefix = "../secret"
			}
			if scenario == "too-many-entries" {
				for i := 0; i < openCodeSQLiteDiscoveryEntryLimit; i++ {
					name := filepath.Join(root, "unrelated-"+strconv.Itoa(i))
					if err := os.WriteFile(name, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, err := localOpenCodeSQLiteSourcesWithStat(ctx, roots, prefix, stat)
			if blocked {
				if err != nil || len(got) != 1 || got[0].Path != valid {
					t.Fatalf("locked root changed discovery: %+v %v", got, err)
				}
				return
			}
			if got != nil || err == nil || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "private path") {
				t.Fatalf("not fail closed: %+v %v", got, err)
			}
		})
	}
}
