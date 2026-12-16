package attributionparity

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sampleTurns(texts ...string) []*turnEvidence {
	var turns []*turnEvidence
	for i, text := range texts {
		raw, _ := json.Marshal([]string{text})
		r := activity{Alias: fmt.Sprint(i), Logical: "conversation", Agent: "hermes", Chunks: string(raw), Repository: sql.NullString{String: "demo", Valid: true}, UTC: time.Unix(int64(60*i), 0).UTC().Format(time.RFC3339)}
		a := newTurn(r, nil)
		for id, title := range map[string]string{"A": "Calibrate lunar spectrometer", "B": "Publish bakery timetable"} {
			a.consider(id, map[string]any{"title": title, "canonical_url": "https://example.test/owner/demo/issues/" + id}, cue{Related: true, Score: 5, Rank: 1})
		}
		turns = append(turns, a)
	}
	orderTurns(turns)
	return turns
}

func TestSegmentScopeAndSwitch(t *testing.T) {
	p := segmentPolicy{Width: 12, Hybrid: true, Relax: true}
	turns := sampleTurns("Calibrate lunar spectrometer", "Continue", "Publish bakery timetable", "Continue")
	for i, want := range []string{"A", "A", "B", "B"} {
		if got := p.expand(turns, i); len(got) != 1 || got[0].Task != want {
			t.Fatalf("turn %d: %+v", i, got)
		}
	}
	for _, interruption := range []string{"Work on my personal project", "Switch to a different task", "[System: event]", "password: confidential", "Review unrelated freight invoices"} {
		turns = sampleTurns("Calibrate lunar spectrometer", interruption, "Continue")
		if got := p.expand(turns, 2); len(got) > 0 {
			t.Errorf("crossed %q: %v", interruption, got)
		}
	}
	for _, change := range []func(*turnEvidence){
		func(a *turnEvidence) { a.Row.Agent = "claude" },
		func(a *turnEvidence) { a.Row.Logical = "different worker" },
		func(a *turnEvidence) { a.Row.Repository.String = "other/demo" },
		func(a *turnEvidence) { a.Row.Branch = sql.NullString{String: "different", Valid: true} },
		func(a *turnEvidence) { a.Time = a.Time.Add(72 * time.Hour) },
		func(a *turnEvidence) { a.Safe = false },
	} {
		turns = sampleTurns("Calibrate lunar spectrometer", "Continue")
		change(turns[1])
		if got := p.expand(turns, 1); len(got) != 0 {
			t.Errorf("boundary ignored: %v", got)
		}
	}
}

func TestSegmentPriorLifetimeAndRebuild(t *testing.T) {
	texts := []string{"Continue"}
	for range 40 {
		texts = append(texts, "Continue")
	}
	turns := sampleTurns(texts...)
	p := segmentPolicy{Width: 12, OnlyVerified: true, Prior: map[string]string{"0": "B"}}
	for i := 1; i < len(turns); i++ {
		got := p.expand(turns, i)
		if i <= 12 && (len(got) != 1 || got[0].Depth != i || got[0].From != "0") || i > 12 && len(got) != 0 {
			t.Fatalf("wrong scope at %d: %v", i, got)
		}
	}
	delete(p.Prior, "0")
	if len(p.expand(turns, 1)) != 0 {
		t.Fatal("rejected prior retained")
	}
	p.Prior["0"] = "revoked"
	if len(p.expand(turns, 1)) != 0 {
		t.Fatal("unknown task retained")
	}
	hybrid := segmentPolicy{Width: 12, Hybrid: true}
	original := sampleTurns("Publish bakery timetable", "Continue")
	if len(hybrid.expand(original, 1)) != 1 {
		t.Fatal("missing original evidence")
	}
	edited := sampleTurns("Review utility tariffs", "Continue")
	if len(hybrid.expand(edited, 1)) != 0 {
		t.Fatal("stale evidence retained")
	}
}

func TestSegmentHistoricalIsolation(t *testing.T) {
	a := sampleTurns("Check the failed calibration report", "Check the failed calibration report for lunar spectrometer")
	p := segmentPolicy{Width: 12, Hybrid: true}
	if got := p.expand(a, 0); len(got) != 0 {
		t.Fatal("future leakage")
	}
	p.Later = true
	if got := p.expand(a, 0); len(got) != 1 || got[0].Depth != -1 {
		t.Fatalf("missing later evidence: %v", got)
	}
}

func TestSegmentDesktopProof(t *testing.T) {
	root := t.TempDir()
	folder := "files-pasted-by-the-user-spectrometer"
	meta := map[string]any{"id": "s", "originator": "Codex Desktop", "runtime_workspace_roots": []string{root}, "cwd": filepath.Join(root, "2026-02-11", folder)}
	path := filepath.Join(root, "native")
	write := func() {
		raw, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": meta})
		if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if DesktopContainer(path, "s") != folder || DesktopContainer(path, "other") != "" {
		t.Fatal("native identity check")
	}
	meta["git"] = map[string]any{"branch": "main"}
	write()
	if DesktopContainer(path, "s") != "" {
		t.Fatal("Git workspace reinterpreted")
	}
	projects := map[string]string{}
	for _, owner := range []string{"alpha", "beta"} {
		registerProject(projects, "https://example.test/"+owner+"/spectrometer/issues/1")
	}
	if projects["spectrometer"] != "" {
		t.Fatal("ambiguous repository")
	}
}

func TestSegmentRedactsIdentityFields(t *testing.T) {
	for _, s := range []string{"GitHub login: absentsample", "Actor identity: account:absentsample", "username=absentsample", "gitlab:absentsample", "message @absentsample"} {
		if strings.Contains(segmentText(s), "absentsample") {
			t.Fatal("account field leaked")
		}
	}
}
