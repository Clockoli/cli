package ai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func hermesDiscoveryFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HERMES_HOME", root)
	return root
}

func TestLocalHermesSQLiteSourcesInventory(t *testing.T) {
	root := hermesDiscoveryFixture(t)
	if got, err := LocalHermesSQLiteSources(context.Background()); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, p := range []string{"state.db", "profiles/alpha/state.db", "profiles/beta/state.db"} {
		path := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LocalHermesSQLiteSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []LocalActivitySource{}
	for _, p := range []string{"state.db", "profiles/alpha/state.db", "profiles/beta/state.db"} {
		canonical, err := filepath.EvalSymlinks(filepath.Join(root, p))
		if err != nil {
			t.Fatal(err)
		}
		identity := ""
		for _, source := range got {
			if source.Path == canonical {
				identity = source.FileIdentity
			}
		}
		want = append(want, LocalActivitySource{Harness: "hermes", Type: "sqlite", Path: canonical, FileIdentity: identity})
		if want[len(want)-1].FileIdentity == "" {
			t.Fatal("discovery omitted main file identity")
		}
	}
	sort.Slice(want, func(i, j int) bool { return want[i].Path < want[j].Path })
	// Sources are sorted by canonical absolute path.
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inventory: %v", got)
	}
}

func TestLocalHermesSQLiteSourcesAliasAndAbsentRoot(t *testing.T) {
	root := hermesDiscoveryFixture(t)
	db := filepath.Join(root, "state.db")
	if err := os.WriteFile(db, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "profiles"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(root, "profiles", "alias")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	got, err := LocalHermesSQLiteSources(context.Background())
	canonicalDB, e := filepath.EvalSymlinks(db)
	if e != nil {
		t.Fatal(e)
	}
	if err != nil || len(got) != 1 || got[0].Path != canonicalDB {
		t.Fatalf("dedup: %v %v", got, err)
	}
	t.Setenv("HERMES_HOME", filepath.Join(root, "missing"))
	got, err = LocalHermesSQLiteSources(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("missing root: %v %v", got, err)
	}
}

func TestLocalHermesSQLiteSourcesHardlinkedMainsFailClosed(t *testing.T) {
	root := hermesDiscoveryFixture(t)
	main := filepath.Join(root, "state.db")
	profile := filepath.Join(root, "profiles", "private-secret", "state.db")
	if err := os.MkdirAll(filepath.Dir(profile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(main, []byte("closed-main"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(main, profile); err != nil {
		if errors.Is(err, errors.ErrUnsupported) {
			t.Skipf("filesystem does not support hard links: %v", err)
		}
		t.Fatal(err)
	}
	for _, sidecars := range []bool{true, false} {
		if sidecars {
			for path, content := range map[string]string{main + "-wal": "root WAL", profile + "-wal": "profile WAL"} {
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		got, err := LocalHermesSQLiteSources(context.Background())
		if err == nil || got != nil || err.Error() != "Hermes SQLite source discovery failed" || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "private-secret") {
			t.Fatalf("hardlinked mains (sidecars %t): sources=%v error=%v", sidecars, got, err)
		}
		if sidecars {
			if err := os.Remove(main + "-wal"); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(profile + "-wal"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestLocalHermesSQLiteSourcesUnsafeAndBound(t *testing.T) {
	root := hermesDiscoveryFixture(t)

	if err := os.MkdirAll(filepath.Join(root, "profiles"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "state.db"), 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := LocalHermesSQLiteSources(context.Background()); err == nil || got != nil || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "private-secret") {
		t.Fatalf("bad file type: %v %v", got, err)
	}
	if err := os.Remove(filepath.Join(root, "state.db")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4097; i++ {
		if err := os.WriteFile(filepath.Join(root, "profiles", fmt.Sprintf("entry-%04d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := LocalHermesSQLiteSources(context.Background()); err == nil || got != nil || strings.Contains(err.Error(), root) {
		t.Fatalf("bound: %v %v", got, err)
	}

}

func TestLocalHermesSQLiteSourcesRetargetAndRemoval(t *testing.T) {
	t.Run("earlier alias retargeted during later profile", func(t *testing.T) {
		root := hermesDiscoveryFixture(t)
		for _, name := range []string{"one.db", "two.db"} {
			if e := os.WriteFile(filepath.Join(root, name), nil, 0600); e != nil {
				t.Fatal(e)
			}
		}
		alias := filepath.Join(root, "state.db")
		if e := os.Symlink(filepath.Join(root, "one.db"), alias); e != nil {
			t.Skipf("symlink: %v", e)
		}
		profileDB := filepath.Join(root, "profiles", "work", "state.db")
		if e := os.MkdirAll(filepath.Dir(profileDB), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(profileDB, nil, 0600); e != nil {
			t.Fatal(e)
		}
		changed := false
		got, err := localHermesSQLiteSourcesWithStat(context.Background(), root, func(path string) (os.FileInfo, error) {
			info, e := os.Stat(path)
			if filepath.Base(path) == "state.db" && filepath.Base(filepath.Dir(path)) == "work" && !changed {
				changed = true
				if e2 := os.Remove(alias); e2 != nil {
					t.Fatal(e2)
				}
				if e2 := os.Symlink(filepath.Join(root, "two.db"), alias); e2 != nil {
					t.Fatal(e2)
				}
			}
			return info, e
		})
		if !changed || err == nil || got != nil {
			t.Fatalf("late retarget: %v %v", got, err)
		}
	})
	t.Run("candidate retarget during stat", func(t *testing.T) {
		root := hermesDiscoveryFixture(t)
		first, second := filepath.Join(root, "first.db"), filepath.Join(root, "second.db")
		for _, path := range []string{first, second} {
			if e := os.WriteFile(path, nil, 0600); e != nil {
				t.Fatal(e)
			}
		}
		alias := filepath.Join(root, "state.db")
		if e := os.Symlink(first, alias); e != nil {
			t.Skipf("symlink: %v", e)
		}
		changed := false
		got, err := localHermesSQLiteSourcesWithStat(context.Background(), root, func(path string) (os.FileInfo, error) {
			info, e := os.Stat(path)
			if filepath.Base(path) == "first.db" && !changed {
				changed = true
				if e2 := os.Remove(alias); e2 != nil {
					t.Fatal(e2)
				}
				if e2 := os.Symlink(second, alias); e2 != nil {
					t.Fatal(e2)
				}
			}
			return info, e
		})
		if !changed || err == nil || got != nil || strings.Contains(err.Error(), root) {
			t.Fatalf("retarget: %v %v", got, err)
		}
	})
	t.Run("profile removed after enumeration", func(t *testing.T) {
		root := hermesDiscoveryFixture(t)
		profiles := filepath.Join(root, "profiles")
		for _, name := range []string{"alpha", "beta"} {
			if e := os.MkdirAll(filepath.Join(profiles, name), 0700); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(filepath.Join(profiles, name, "state.db"), nil, 0600); e != nil {
				t.Fatal(e)
			}
		}
		changed := false
		got, err := localHermesSQLiteSourcesWithStat(context.Background(), root, func(path string) (os.FileInfo, error) {
			info, e := os.Stat(path)
			if filepath.Base(path) == "state.db" && filepath.Base(filepath.Dir(path)) == "alpha" && !changed {
				changed = true
				if e2 := os.RemoveAll(filepath.Join(profiles, "beta")); e2 != nil {
					t.Fatal(e2)
				}
			}
			return info, e
		})
		if !changed || err == nil || got != nil {
			t.Fatalf("removed: %v %v", got, err)
		}
	})
}

func TestLocalHermesSQLiteSourcesInjectedErrorsAndChanges(t *testing.T) {
	t.Run("unreadable root", func(t *testing.T) {
		root := hermesDiscoveryFixture(t)
		got, err := localHermesSQLiteSourcesWithStat(context.Background(), root, func(path string) (os.FileInfo, error) { return nil, errors.New("secret " + path) })
		if err == nil || got != nil || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unreadable: %v %v", got, err)
		}
	})
	t.Run("late profile in prior root", func(t *testing.T) {
		root := hermesDiscoveryFixture(t)
		profiles := filepath.Join(root, "profiles")
		if err := os.Mkdir(profiles, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(profiles, "initial"), 0700); err != nil {
			t.Fatal(err)
		}
		later := filepath.Join(profiles, "initial", "state.db")
		if err := os.WriteFile(later, nil, 0600); err != nil {
			t.Fatal(err)
		}
		original, err := os.Stat(profiles)
		if err != nil {
			t.Fatal(err)
		}
		changed := false
		got, err := localHermesSQLiteSourcesWithStat(context.Background(), root, func(path string) (os.FileInfo, error) {
			info, e := os.Stat(path)
			if (path == later || filepath.Base(path) == "state.db" && filepath.Base(filepath.Dir(path)) == "initial") && !changed {
				changed = true
				if e2 := os.Mkdir(filepath.Join(profiles, "late"), 0700); e2 != nil {
					t.Fatal(e2)
				}
				if e2 := os.WriteFile(filepath.Join(profiles, "late", "state.db"), nil, 0600); e2 != nil {
					t.Fatal(e2)
				}
				if e2 := os.Chtimes(profiles, original.ModTime(), original.ModTime()); e2 != nil {
					t.Fatal(e2)
				}
			}
			return info, e
		})
		if err == nil || got != nil || !changed {
			t.Fatalf("late profile: %v %v", got, err)
		}
	})
}

func TestLocalHermesSQLiteSourcesFinalCandidateMutation(t *testing.T) {
	t.Run("profile main becomes hardlink after initial check", func(t *testing.T) {
		root := hermesDiscoveryFixture(t)
		main := filepath.Join(root, "state.db")
		profile := filepath.Join(root, "profiles", "private-secret", "state.db")
		if err := os.MkdirAll(filepath.Dir(profile), 0700); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{main, profile} {
			if err := os.WriteFile(path, []byte("closed-main"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		canonicalMain, err := filepath.EvalSymlinks(main)
		if err != nil {
			t.Fatal(err)
		}
		profileDir, err := os.Stat(filepath.Dir(profile))
		if err != nil {
			t.Fatal(err)
		}
		originalMain, err := os.Stat(main)
		if err != nil {
			t.Fatal(err)
		}
		originalProfile, err := os.Stat(profile)
		if err != nil || os.SameFile(originalMain, originalProfile) {
			t.Fatalf("fixture needs distinct mains: %v", err)
		}
		// The root candidate is checked first in each final pass. By then the
		// distinct profile main has already passed its initial candidate check.
		firstFinalCall := 2
		if canonicalMain == main {
			firstFinalCall = 3 // initial alias and canonical stats
		}
		calls, checkedProfile, changed := 0, false, false
		got, err := localHermesSQLiteSourcesWithStat(context.Background(), root, func(path string) (os.FileInfo, error) {
			info, e := os.Stat(path)
			if path == profile {
				checkedProfile = true
			}
			if path == canonicalMain {
				calls++
				if calls == firstFinalCall {
					if !checkedProfile {
						t.Fatal("profile was not checked before retarget")
					}
					changed = true
					if e2 := os.Remove(profile); e2 != nil {
						t.Fatal(e2)
					}
					if e2 := os.Link(main, profile); e2 != nil {
						if errors.Is(e2, errors.ErrUnsupported) {
							t.Skipf("filesystem does not support hard links: %v", e2)
						}
						t.Fatal(e2)
					}
					if e2 := os.Chtimes(filepath.Dir(profile), profileDir.ModTime(), profileDir.ModTime()); e2 != nil {
						t.Fatal(e2)
					}
				}
			}
			return info, e
		})
		linkedProfile, linkErr := os.Stat(profile)
		finalDir, dirErr := os.Stat(filepath.Dir(profile))
		if linkErr != nil || dirErr != nil || !os.SameFile(originalMain, linkedProfile) || !finalDir.ModTime().Equal(profileDir.ModTime()) {
			t.Fatalf("hardlink or restored directory mtime missing: link=%v dir=%v", linkErr, dirErr)
		}
		if !changed || got != nil || err == nil || err.Error() != "Hermes SQLite source discovery failed" || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "private-secret") {
			t.Fatalf("late hardlink (root stat calls %d): sources=%v error=%v", calls, got, err)
		}
	})
	t.Run("profile appears after directory re-enumeration", func(t *testing.T) {
		root := hermesDiscoveryFixture(t)
		profiles := filepath.Join(root, "profiles")
		alpha := filepath.Join(profiles, "alpha", "state.db")
		if err := os.MkdirAll(filepath.Dir(alpha), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(alpha, nil, 0600); err != nil {
			t.Fatal(err)
		}
		canonicalAlpha, err := filepath.EvalSymlinks(alpha)
		if err != nil {
			t.Fatal(err)
		}
		firstFinalCall := 2 // initial canonical stat, then first final pass
		if canonicalAlpha == alpha {
			firstFinalCall = 3 // initial alias and canonical stats use the same path
		}
		original, err := os.Stat(profiles)
		if err != nil {
			t.Fatal(err)
		}
		calls, changed := 0, false
		got, err := localHermesSQLiteSourcesWithStat(context.Background(), root, func(path string) (os.FileInfo, error) {
			info, e := os.Stat(path)
			if path == canonicalAlpha {
				calls++
				if calls == firstFinalCall {
					changed = true
					gamma := filepath.Join(profiles, "gamma", "state.db")
					if e2 := os.MkdirAll(filepath.Dir(gamma), 0700); e2 != nil {
						t.Fatal(e2)
					}
					if e2 := os.WriteFile(gamma, nil, 0600); e2 != nil {
						t.Fatal(e2)
					}
					if e2 := os.Chtimes(profiles, original.ModTime(), original.ModTime()); e2 != nil {
						t.Fatal(e2)
					}
				}
			}
			return info, e
		})
		if !changed || got != nil || err == nil || strings.Contains(err.Error(), root) {
			t.Fatalf("final profile mutation (calls %d): %v %v", calls, got, err)
		}
	})
	t.Run("earlier candidate retargets during last candidate check", func(t *testing.T) {
		root := hermesDiscoveryFixture(t)
		first, second := filepath.Join(root, "first.db"), filepath.Join(root, "second.db")
		for _, path := range []string{first, second} {
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		rootAlias := filepath.Join(root, "state.db")
		if err := os.Symlink(first, rootAlias); err != nil {
			t.Skipf("symlink: %v", err)
		}
		alpha := filepath.Join(root, "profiles", "alpha", "state.db")
		if err := os.MkdirAll(filepath.Dir(alpha), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(alpha, nil, 0600); err != nil {
			t.Fatal(err)
		}
		canonicalAlpha, err := filepath.EvalSymlinks(alpha)
		if err != nil {
			t.Fatal(err)
		}
		firstFinalCall := 2
		if canonicalAlpha == alpha {
			firstFinalCall = 3
		}
		calls, changed := 0, false
		got, err := localHermesSQLiteSourcesWithStat(context.Background(), root, func(path string) (os.FileInfo, error) {
			info, e := os.Stat(path)
			if path == canonicalAlpha {
				calls++
				// The root alias was already checked in this final pass.
				if calls == firstFinalCall {
					changed = true
					if e2 := os.Remove(rootAlias); e2 != nil {
						t.Fatal(e2)
					}
					if e2 := os.Symlink(second, rootAlias); e2 != nil {
						t.Fatal(e2)
					}
				}
			}
			return info, e
		})
		if !changed || got != nil || err == nil || strings.Contains(err.Error(), root) {
			t.Fatalf("final retarget (calls %d): %v %v", calls, got, err)
		}
	})
}
