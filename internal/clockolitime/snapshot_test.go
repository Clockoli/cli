package clockolitime

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testID = "01K3X7Q8N8F4J7R2JQZ5AKP1MD"

func sample() map[string]any {
	return map[string]any{
		"schema_version": float64(1), "id": testID, "record_type": "work",
		"actor":       map[string]any{"kind": "human", "id": "github:123", "name": "tester"},
		"work_item":   map[string]any{"kind": "github_issue", "id": "url:https://github.com/acme/foo/issues/123", "url": "https://github.com/acme/foo/issues/123", "title": "Fix bug"},
		"activity":    map[string]any{"state": "completed", "started_at": "2026-08-26T08:15:00.000Z", "ended_at": "2026-08-26T09:42:00.000Z", "local_date": "2026-08-26", "timezone": "Europe/Berlin"},
		"producer":    map[string]any{"kind": "browser_extension", "name": "clockoli-chrome", "version": "0.2.0"},
		"description": "", "metadata": map[string]any{}, "metrics": map[string]any{},
		"created_at": "2026-08-26T09:42:05.000Z", "updated_at": "2026-08-26T09:42:05.000Z",
	}
}
func runningSample() map[string]any {
	r := sample()
	r["id"] = "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	a := r["activity"].(map[string]any)
	a["state"] = "running"
	a["ended_at"] = nil
	return r
}

func TestSnapshotKeepsValidatedDescriptionTransient(t *testing.T) {
	r := sample()
	r["description"] = "Repair synthetic streaming retries"
	dir := fixture(t, r)
	snapshot, err := LoadDirectory(dir, "tester", Partial)
	if err != nil || len(snapshot.Records) != 1 || snapshot.Records[0].Description != "Repair synthetic streaming retries" {
		t.Fatal("validated task description missing from local matching projection")
	}
}

func TestSnapshotTitleMatchesStoredClockoliNormalization(t *testing.T) {
	for _, title := range []string{"A\u00a0B", "A   B", strings.Repeat("😀", 150)} {
		r := sample()
		r["work_item"].(map[string]any)["title"] = title
		_, err := LoadDirectory(fixture(t, r), "tester", Partial)
		if title == "A   B" {
			if err == nil {
				t.Fatal("accepted unnormalized ASCII spaces")
			}
		} else if err != nil {
			t.Fatalf("rejected extension-valid title: %v", err)
		}
	}
}

func TestRejectMismatchedURLDerivedTaskIdentity(t *testing.T) {
	r := sample()
	r["work_item"].(map[string]any)["url"] = "https://github.com/acme/foo/issues/124"
	dir := fixture(t, r)
	if s, err := LoadDirectory(dir, "tester", Partial); err == nil || len(s.Records) != 0 {
		t.Fatalf("mismatched URL-derived task identity accepted: %+v %v", s, err)
	}
}

func TestInvalidTimezoneErrorOmitsInput(t *testing.T) {
	r := sample()
	const canary = "SYNTHETIC-TIMEZONE-CANARY"
	r["activity"].(map[string]any)["timezone"] = canary
	dir := fixture(t, r)
	if _, err := LoadDirectory(dir, "tester", Partial); err == nil || strings.Contains(err.Error(), canary) {
		t.Fatal("invalid timezone was accepted or leaked in the error")
	}
}

func writeSampleIndex(t *testing.T, dir string) {
	t.Helper()
	indexDir := filepath.Join(dir, ".clockoli")
	if err := os.Mkdir(indexDir, 0700); err != nil {
		t.Fatal(err)
	}
	index, err := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{
		"https://github.com/acme/foo/issues/123": map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{testID}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "tasks.json"), index, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRunningRecordIsValidatedButNotProjected(t *testing.T) {
	for _, location := range []string{"monthly", "active"} {
		for _, marker := range []Completeness{Partial, Complete} {
			t.Run(location+"/"+string(marker), func(t *testing.T) {
				running := runningSample()
				dir := fixture(t, sample())
				b, _ := json.Marshal(running)
				if location == "monthly" {
					path := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
					f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := f.Write(append(b, '\n')); err != nil {
						t.Fatal(err)
					}
					if err := f.Close(); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.Mkdir(filepath.Join(dir, "active"), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "active", "tester.json"), append(b, '\n'), 0600); err != nil {
						t.Fatal(err)
					}
				}
				writeSampleIndex(t, dir)
				s, err := LoadDirectory(dir, "tester", marker)
				if err != nil || s.Completeness != marker || len(s.Records) != 1 || s.Records[0].ID != testID {
					t.Fatalf("running record affected completed projection: %+v %v", s, err)
				}
			})
		}
	}
}

func TestRejectMalformedRunningRecords(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"missing end":   func(r map[string]any) { delete(r["activity"].(map[string]any), "ended_at") },
		"non-null end":  func(r map[string]any) { r["activity"].(map[string]any)["ended_at"] = "2026-08-26T09:42:00.000Z" },
		"bad date":      func(r map[string]any) { r["activity"].(map[string]any)["local_date"] = "2026-09-01" },
		"bad actor":     func(r map[string]any) { r["actor"].(map[string]any)["id"] = "" },
		"bad timestamp": func(r map[string]any) { r["activity"].(map[string]any)["started_at"] = "bad" },
	} {
		t.Run(name, func(t *testing.T) {
			r := runningSample()
			change(r)
			dir := fixture(t, sample(), r)
			writeSampleIndex(t, dir)
			for _, marker := range []Completeness{Partial, Complete} {
				if s, err := LoadDirectory(dir, "tester", marker); err == nil || len(s.Records) != 0 {
					t.Fatalf("malformed running accepted: %+v %v", s, err)
				}
			}
		})
	}
}

func TestRunningRecordCannotHideDuplicateOrIndexMismatch(t *testing.T) {
	r := runningSample()
	r["id"] = testID
	dir := fixture(t, sample(), r)
	writeSampleIndex(t, dir)
	if _, err := LoadDirectory(dir, "tester", Complete); err == nil {
		t.Fatal("running duplicate accepted")
	}
	r["id"] = "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	dir = fixture(t, sample(), r)
	writeSampleIndex(t, dir)
	indexPath := filepath.Join(dir, ".clockoli", "tasks.json")
	b, _ := os.ReadFile(indexPath)
	b = bytes.Replace(b, []byte(`"sessionCount":1`), []byte(`"sessionCount":2`), 1)
	b = bytes.Replace(b, []byte(`"recordIds":["`+testID+`"]`), []byte(`"recordIds":["`+testID+`","01K3X7Q8N8F4J7R2JQZ5AKP1ME"]`), 1)
	if err := os.WriteFile(indexPath, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDirectory(dir, "tester", Complete); err == nil {
		t.Fatal("running record counted in completed index")
	}
}

func TestActiveRecordShapeAndCrossFileChecks(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"completed": func(r map[string]any) {
			r["activity"].(map[string]any)["state"] = "completed"
			r["activity"].(map[string]any)["ended_at"] = "2026-08-26T09:42:00.000Z"
		},
		"missing end":          func(r map[string]any) { delete(r["activity"].(map[string]any), "ended_at") },
		"bad login":            func(r map[string]any) { r["actor"].(map[string]any)["name"] = "other" },
		"duplicate monthly ID": func(r map[string]any) { r["id"] = testID },
	} {
		t.Run(name, func(t *testing.T) {
			dir := fixture(t, sample())
			writeSampleIndex(t, dir)
			if err := os.Mkdir(filepath.Join(dir, "active"), 0700); err != nil {
				t.Fatal(err)
			}
			r := runningSample()
			change(r)
			b, _ := json.Marshal(r)
			if err := os.WriteFile(filepath.Join(dir, "active", "tester.json"), append(b, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			for _, marker := range []Completeness{Partial, Complete} {
				if s, err := LoadDirectory(dir, "tester", marker); err == nil || len(s.Records) != 0 {
					t.Fatalf("invalid active accepted: %+v %v", s, err)
				}
			}
		})
	}
}

func TestRunningOnlyIndexAndActiveBounds(t *testing.T) {
	dir := fixture(t, runningSample())
	indexDir := filepath.Join(dir, ".clockoli")
	if err := os.Mkdir(indexDir, 0700); err != nil {
		t.Fatal(err)
	}
	index, _ := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{}})
	if err := os.WriteFile(filepath.Join(indexDir, "tasks.json"), index, 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadDirectory(dir, "tester", Complete); err != nil || len(s.Records) != 0 {
		t.Fatalf("running-only complete snapshot: %+v %v", s, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "active"), 0700); err != nil {
		t.Fatal(err)
	}
	activePath := filepath.Join(dir, "active", "tester.json")
	if err := os.WriteFile(activePath, bytes.Repeat([]byte("x"), maxRecordBytes+2), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDirectory(dir, "tester", Complete); !errors.Is(err, ErrSnapshotLimit) {
		t.Fatalf("unbounded active record: %v", err)
	}
}

func TestCompleteSnapshotRejectsActiveInPlaceMutation(t *testing.T) {
	dir := fixture(t, sample())
	writeSampleIndex(t, dir)
	if err := os.Mkdir(filepath.Join(dir, "active"), 0700); err != nil {
		t.Fatal(err)
	}
	activePath := filepath.Join(dir, "active", "tester.json")
	b, _ := json.Marshal(runningSample())
	if err := os.WriteFile(activePath, append(b, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(dir, ".clockoli", "tasks.json")
	fired := false
	snapshotAfterRead = func(name string) {
		if name != indexPath || fired {
			return
		}
		fired = true
		content, err := os.ReadFile(activePath)
		if err != nil {
			t.Fatal(err)
		}
		content = bytes.Replace(content, []byte("Fix bug"), []byte("Fix bat"), 1)
		if err := os.WriteFile(activePath, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { snapshotAfterRead = nil }()
	if _, err := LoadDirectory(dir, "tester", Complete); !fired || err == nil {
		t.Fatalf("active cross-file mutation accepted: fired=%v err=%v", fired, err)
	}
}

func fixture(t *testing.T, records ...map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "times", "2026-08")
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, r := range records {
		v, e := json.Marshal(r)
		if e != nil {
			t.Fatal(e)
		}
		b.Write(v)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(p, "tester.jsonl"), []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
func TestSnapshotProjectionAndPartialMarker(t *testing.T) {
	dir := fixture(t, sample())
	s, e := LoadDirectory(dir, "tester", Partial)
	if e != nil {
		t.Fatal(e)
	}
	if s.Completeness != Partial || len(s.Records) != 1 {
		t.Fatalf("snapshot: %+v", s)
	}
	r := s.Records[0]
	if r.ID != testID || r.ActorKind != "human" || r.ActorID != "github:123" || r.TaskKind != "github_issue" || r.TaskID != "url:https://github.com/acme/foo/issues/123" || r.URL != "https://github.com/acme/foo/issues/123" || r.Title != "Fix bug" || r.StartUTC.UnixMilli() != 1787732100000 || !r.EndUTC.After(r.StartUTC) {
		t.Fatalf("projection: %+v", r)
	}
	if _, e := LoadDirectory(dir, "tester", Completeness("")); e == nil {
		t.Fatal("missing completeness accepted")
	}
	if s, e = LoadDirectory(dir, "tester", Complete); e == nil || s.Completeness == Complete {
		t.Fatalf("unindexed complete: %+v %v", s, e)
	}
}

func TestCompleteRequiresMatchingIndex(t *testing.T) {
	dir := fixture(t, sample())
	indexDir := filepath.Join(dir, ".clockoli")
	if err := os.Mkdir(indexDir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDirectory(dir, "tester", Complete); err == nil {
		t.Fatal("missing index accepted")
	}
	index := map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{}}
	b, _ := json.Marshal(index)
	if err := os.WriteFile(filepath.Join(indexDir, "tasks.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDirectory(dir, "tester", Complete); err == nil {
		t.Fatal("empty index with records accepted")
	}
	if err := os.WriteFile(filepath.Join(dir, "times", "2026-08", "tester.jsonl"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadDirectory(dir, "tester", Complete)
	if err != nil || s.Completeness != Complete || len(s.Records) != 0 {
		t.Fatalf("empty indexed snapshot: %+v %v", s, err)
	}
}

func TestSnapshotReadBudgets(t *testing.T) {
	for name, content := range map[string]string{
		"oversize record": strings.Repeat("x", (1<<20)+1) + "\n",
		"oversize file":   strings.Repeat("\n", (32<<20)+1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := fixture(t)
			path := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			s, err := LoadDirectory(dir, "tester", Complete)
			if err == nil || s.Completeness == Complete {
				t.Fatalf("budget accepted: %+v %v", s, err)
			}
			if !errors.Is(err, ErrSnapshotLimit) {
				t.Fatalf("wrong limit error: %v", err)
			}
			if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "xxxx") {
				t.Fatalf("leaked input: %v", err)
			}
		})
	}
}

func TestOversizeTaskIndexIsBounded(t *testing.T) {
	dir := fixture(t)
	indexDir := filepath.Join(dir, ".clockoli")
	if err := os.Mkdir(indexDir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(indexDir, "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxIndexBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadDirectory(dir, "tester", Complete); !errors.Is(err, ErrSnapshotLimit) || s.Completeness == Complete {
		t.Fatalf("index bound: %+v %v", s, err)
	}
}

func TestSnapshotRecordCountLimit(t *testing.T) {
	dir := fixture(t)
	f, err := os.Create(filepath.Join(dir, "times", "2026-08", "tester.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	base, _ := json.Marshal(sample())
	for i := 0; i <= maxSnapshotRecords; i++ {
		id := fmt.Sprintf("%026X", i)
		line := bytes.Replace(base, []byte(testID), []byte(id), 1)
		if _, err := w.Write(line); err != nil {
			t.Fatal(err)
		}
		if err := w.WriteByte('\n'); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := LoadDirectory(dir, "tester", Partial)
	if !errors.Is(err, ErrSnapshotLimit) || s.Completeness == Complete || len(s.Records) != 0 {
		t.Fatalf("count limit: %+v %v", s, err)
	}
}

func TestIndexDurationAcrossTimeDurationRange(t *testing.T) {
	start, err := time.Parse(time.RFC3339Nano, "1000-01-01T00:00:00.999Z")
	if err != nil {
		t.Fatal(err)
	}
	end, err := time.Parse(time.RFC3339Nano, "2000-01-01T00:00:01.000Z")
	if err != nil {
		t.Fatal(err)
	}
	seconds := end.Unix() - start.Unix() - 1
	index := map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{"https://example.com/task": map[string]any{"totalSeconds": seconds, "sessionCount": 1, "recordIds": []string{testID}}}}
	b, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	records := []Record{{ID: testID, TaskKind: "url", TaskID: "url:https://example.com/task", URL: "https://example.com/task", StartUTC: start, EndUTC: end}}
	if err := validateAttributionIndex(b, "tester", records, Complete); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotErrorRedaction(t *testing.T) {
	dir := fixture(t)
	path := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
	if err := os.WriteFile(path, []byte("{secret-value}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadDirectory(dir, "tester", Partial)
	if err == nil || strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("unsafe error: %v", err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected file error: %v", err)
	}
}
func TestSnapshotPathReplacement(t *testing.T) {
	for _, target := range []string{"times", "month", "monthly file", "index directory", "index file", "authorized directory", "ancestor"} {
		t.Run(target, func(t *testing.T) {
			dir := fixture(t, sample())
			indexDir := filepath.Join(dir, ".clockoli")
			if err := os.Mkdir(indexDir, 0700); err != nil {
				t.Fatal(err)
			}
			index, _ := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{}})
			if err := os.WriteFile(filepath.Join(indexDir, "tasks.json"), index, 0600); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			path := map[string]string{
				"times": filepath.Join(dir, "times"), "month": filepath.Join(dir, "times", "2026-08"),
				"monthly file":    filepath.Join(dir, "times", "2026-08", "tester.jsonl"),
				"index directory": indexDir, "index file": filepath.Join(indexDir, "tasks.json"),
				"authorized directory": dir, "ancestor": filepath.Dir(dir),
			}[target]
			if target == "ancestor" {
				base, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(base, "parent")
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				moved := filepath.Join(path, "export")
				if err := os.Rename(dir, moved); err != nil {
					t.Fatal(err)
				}
				dir = moved
			}
			fired := false
			snapshotBeforeOpen = func(name string) {
				if name != path || fired {
					return
				}
				fired = true
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
			}
			defer func() { snapshotBeforeOpen = nil }()
			_, err := LoadDirectory(dir, "tester", Complete)
			if !fired {
				t.Fatal("replacement point not reached")
			}
			if err == nil || strings.Contains(err.Error(), outside) || strings.Contains(err.Error(), dir) {
				t.Fatalf("replacement accepted or path leaked: %v", err)
			}
		})
	}
}

func TestSnapshotRegularFileReplacement(t *testing.T) {
	for _, target := range []string{"monthly", "index"} {
		t.Run(target, func(t *testing.T) {
			dir := fixture(t, sample())
			indexDir := filepath.Join(dir, ".clockoli")
			if err := os.Mkdir(indexDir, 0700); err != nil {
				t.Fatal(err)
			}
			index, _ := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{}})
			if err := os.WriteFile(filepath.Join(indexDir, "tasks.json"), index, 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
			if target == "index" {
				path = filepath.Join(indexDir, "tasks.json")
			}
			fired := false
			snapshotBeforeOpen = func(name string) {
				if name != path || fired {
					return
				}
				fired = true
				content, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			defer func() { snapshotBeforeOpen = nil }()
			_, err := LoadDirectory(dir, "tester", Partial)
			if !fired || err == nil || strings.Contains(err.Error(), dir) {
				t.Fatalf("regular replacement accepted or path leaked: fired=%v err=%v", fired, err)
			}
		})
	}
}

func TestRejectBadRecordsAndPaths(t *testing.T) {
	cases := map[string]func(map[string]any){
		"version":    func(r map[string]any) { r["schema_version"] = float64(2) },
		"id":         func(r map[string]any) { r["id"] = "bad" },
		"actor":      func(r map[string]any) { r["actor"].(map[string]any)["id"] = "" },
		"producer":   func(r map[string]any) { delete(r, "producer") },
		"metrics":    func(r map[string]any) { r["metrics"] = map[string]any{"x": 1} },
		"date":       func(r map[string]any) { r["activity"].(map[string]any)["local_date"] = "2026-09-01" },
		"reversed":   func(r map[string]any) { r["activity"].(map[string]any)["ended_at"] = "2026-08-26T00:00:00Z" },
		"credential": func(r map[string]any) { r["work_item"].(map[string]any)["url"] = "https://user:pass@example.com/task" },
		"credential task ID": func(r map[string]any) {
			r["work_item"].(map[string]any)["id"] = "url:https://user:pass@example.com/task"
		},
		"noncanonical": func(r map[string]any) {
			r["work_item"].(map[string]any)["url"] = "https://github.com/acme/foo/issues/123?secret=x"
		},
		"title":     func(r map[string]any) { r["work_item"].(map[string]any)["title"] = "\nunsafe" },
		"state":     func(r map[string]any) { r["activity"].(map[string]any)["state"] = "running" },
		"timestamp": func(r map[string]any) { r["activity"].(map[string]any)["started_at"] = "2026-02-30T00:00:00Z" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			r := sample()
			change(r)
			if _, e := LoadDirectory(fixture(t, r), "tester", Partial); e == nil {
				t.Fatal("accepted invalid record")
			}
		})
	}
	t.Run("duplicate across files", func(t *testing.T) {
		dir := fixture(t, sample())
		p := filepath.Join(dir, "times", "2026-09")
		os.MkdirAll(p, 0700)
		b, _ := json.Marshal(sample())
		os.WriteFile(filepath.Join(p, "tester.jsonl"), append(b, '\n'), 0600)
		if _, e := LoadDirectory(dir, "tester", Partial); e == nil {
			t.Fatal("duplicate accepted")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := fixture(t, sample())
		target := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
		os.Remove(target)
		os.Symlink(filepath.Join(dir, "outside"), target)
		if _, e := LoadDirectory(dir, "tester", Partial); e == nil {
			t.Fatal("symlink accepted")
		}
	})
	t.Run("symlinked authorized directory", func(t *testing.T) {
		dir := fixture(t, sample())
		alias := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(dir, alias); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadDirectory(alias, "tester", Complete); err == nil {
			t.Fatal("directory symlink accepted")
		}
	})
	t.Run("unexpected user", func(t *testing.T) {
		dir := fixture(t, sample())
		if _, e := LoadDirectory(dir, "other", Partial); e == nil {
			t.Fatal("wrong user accepted")
		}
	})
	t.Run("bad login", func(t *testing.T) {
		if _, e := LoadDirectory(t.TempDir(), "../escape", Partial); e == nil {
			t.Fatal("path accepted")
		}
	})
	t.Run("blank line", func(t *testing.T) {
		dir := fixture(t, sample())
		p := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, append(b, '\n'), 0600)
		if _, e := LoadDirectory(dir, "tester", Partial); e == nil {
			t.Fatal("blank accepted")
		}
	})
}

func TestCompleteIndexSortedFlooredAndScoped(t *testing.T) {
	r1 := sample()
	r1["activity"].(map[string]any)["ended_at"] = "2026-08-26T09:42:00.999Z"
	r2 := sample()
	id2 := "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	r2["id"] = id2
	r2["activity"].(map[string]any)["started_at"] = "2026-08-26T10:00:00.000Z"
	r2["activity"].(map[string]any)["ended_at"] = "2026-08-26T10:00:01.999Z"
	dir := fixture(t, r1, r2)
	indexDir := filepath.Join(dir, ".clockoli")
	if err := os.Mkdir(indexDir, 0700); err != nil {
		t.Fatal(err)
	}
	ids := []string{testID, id2}
	summary := map[string]any{"totalSeconds": 5221, "sessionCount": 2, "recordIds": ids}
	idx := map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{"https://github.com/acme/foo/issues/123": summary}}
	write := func() {
		t.Helper()
		b, _ := json.Marshal(idx)
		if err := os.WriteFile(filepath.Join(indexDir, "tasks.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if s, err := LoadDirectory(dir, "tester", Complete); err != nil || len(s.Records) != 2 {
		t.Fatalf("floored complete: %+v %v", s, err)
	}
	for name, change := range map[string]func(){
		"wrong total": func() { summary["totalSeconds"] = 5222 },
		"wrong count": func() { summary["sessionCount"] = 1 },
		"unsorted":    func() { summary["recordIds"] = []string{id2, testID} },
		"wrong task":  func() { idx["tasks"] = map[string]any{"https://example.com/other": summary} },
	} {
		t.Run(name, func(t *testing.T) {
			summary["totalSeconds"] = 5221
			summary["sessionCount"] = 2
			summary["recordIds"] = ids
			idx["tasks"] = map[string]any{"https://github.com/acme/foo/issues/123": summary}
			change()
			write()
			if s, err := LoadDirectory(dir, "tester", Complete); err == nil || s.Completeness == Complete {
				t.Fatalf("inconsistent index accepted: %+v %v", s, err)
			}
		})
	}
	if err := os.Remove(filepath.Join(indexDir, "tasks.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "times", "2026-08", "tester.jsonl"), filepath.Join(indexDir, "tasks.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDirectory(dir, "tester", Complete); err == nil {
		t.Fatal("symlinked index accepted")
	}
}

func TestOptionalIdentityAndIndexConsistency(t *testing.T) {
	r := sample()
	delete(r["work_item"].(map[string]any), "url")
	dir := fixture(t, r)
	s, e := LoadDirectory(dir, "tester", Partial)
	if e != nil || len(s.Records) != 1 || s.Records[0].URL != "" {
		t.Fatalf("optional URL: %+v %v", s, e)
	}
	r["work_item"].(map[string]any)["url"] = "owner/Project/task-slug"
	r["work_item"].(map[string]any)["kind"] = "url"
	r["work_item"].(map[string]any)["id"] = "url:owner/Project/task-slug"
	dir = fixture(t, r)
	s, e = LoadDirectory(dir, "tester", Partial)
	if e != nil || s.Records[0].URL != "owner/Project/task-slug" {
		t.Fatalf("bare identity: %+v %v", s, e)
	}
	indexDir := filepath.Join(dir, ".clockoli")
	if e := os.Mkdir(indexDir, 0700); e != nil {
		t.Fatal(e)
	}
	index := map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{"owner/Project/task-slug": map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{testID}}}}
	writeIndex := func() {
		t.Helper()
		b, _ := json.Marshal(index)
		if e := os.WriteFile(filepath.Join(indexDir, "tasks.json"), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	writeIndex()
	if _, e := LoadDirectory(dir, "tester", Complete); e != nil {
		t.Fatalf("valid index: %v", e)
	}
	summary := index["tasks"].(map[string]any)["owner/Project/task-slug"].(map[string]any)
	summary["totalSeconds"] = 1
	writeIndex()
	if _, e := LoadDirectory(dir, "tester", Complete); e == nil {
		t.Fatal("accepted inconsistent complete index")
	}
	if _, e := LoadDirectory(dir, "tester", Partial); e != nil {
		t.Fatalf("partial index: %v", e)
	}
	summary["recordIds"] = []string{"BAD"}
	writeIndex()
	if _, e := LoadDirectory(dir, "tester", Partial); e == nil {
		t.Fatal("accepted invalid index record ID")
	}
}

func TestCompleteIndexRejectsUnprovenTaskIdentity(t *testing.T) {
	for _, tc := range []struct{ name, kind, id, url, index string }{
		{"mismatched ID same URL", "github_issue", "url:https://github.com/acme/foo/issues/999", "https://github.com/acme/foo/issues/123", "https://github.com/acme/foo/issues/123"},
		{"unknown identity without URL", "github_issue", "native:unverified", "", "https://github.com/acme/foo/issues/123"},
		{"wrong kind", "github_pr", "url:https://github.com/acme/foo/issues/123", "https://github.com/acme/foo/issues/123", "https://github.com/acme/foo/issues/123"},
		{"bare URL-derived identity", "url", "url:owner/Project/task-slug", "", "owner/Project/task-slug"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := sample()
			item := r["work_item"].(map[string]any)
			item["kind"], item["id"] = tc.kind, tc.id
			if tc.url == "" {
				delete(item, "url")
			} else {
				item["url"] = tc.url
			}
			dir := fixture(t, r)
			indexDir := filepath.Join(dir, ".clockoli")
			if err := os.Mkdir(indexDir, 0700); err != nil {
				t.Fatal(err)
			}
			idx, _ := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{tc.index: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{testID}}}})
			if err := os.WriteFile(filepath.Join(indexDir, "tasks.json"), idx, 0600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadDirectory(dir, "tester", Complete)
			if tc.name == "bare URL-derived identity" && err != nil {
				t.Fatal(err)
			}
			if tc.name != "bare URL-derived identity" && err == nil {
				t.Fatal("unproven task identity accepted")
			}
		})
	}
}

func TestCompleteSnapshotRejectsInPlaceCrossFileMutation(t *testing.T) {
	for _, target := range []string{"monthly", "index"} {
		t.Run(target, func(t *testing.T) {
			dir := fixture(t, sample())
			indexDir := filepath.Join(dir, ".clockoli")
			if err := os.Mkdir(indexDir, 0700); err != nil {
				t.Fatal(err)
			}
			idx, _ := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{"https://github.com/acme/foo/issues/123": map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{testID}}}})
			indexPath := filepath.Join(indexDir, "tasks.json")
			if err := os.WriteFile(indexPath, idx, 0600); err != nil {
				t.Fatal(err)
			}
			monthlyPath := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
			path := indexPath
			if target == "monthly" {
				path = monthlyPath
			}
			fired := false
			snapshotAfterRead = func(name string) {
				if name != indexPath || fired {
					return
				}
				fired = true
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if target == "monthly" {
					b = bytes.Replace(b, []byte("Fix bug"), []byte("Fix bat"), 1)
				} else {
					b = bytes.Replace(b, []byte("5220"), []byte("5221"), 1)
				}
				if err := os.WriteFile(path, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			defer func() { snapshotAfterRead = nil }()
			s, err := LoadDirectory(dir, "tester", Complete)
			if !fired || err == nil || s.Completeness == Complete || strings.Contains(err.Error(), dir) {
				t.Fatalf("mixed revisions accepted or path leaked: fired=%v err=%v", fired, err)
			}
		})
	}
}
