package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

type multiSourceMeteredProvider struct{ calls int }

func (p *multiSourceMeteredProvider) Run(_ context.Context, r attributionprovider.Request) (attributionprovider.Result, error) {
	p.calls++
	if len(r.Candidates) != 2 || !r.Consent {
		return attributionprovider.Result{}, attributionprovider.ErrInvalidRequest
	}
	return attributionprovider.Result{Decision: attributionprovider.DecisionMatched, Selections: []string{r.Candidates[0].ID, r.Candidates[1].ID}, InputTokens: 7, OutputTokens: 3}, nil
}

func TestReconcileTwoSourcesSameScopeReplacementAndUsage(t *testing.T) {
	dir := timeExport(t)
	monthly := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
	original, err := os.ReadFile(monthly)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(original), &record); err != nil {
		t.Fatal(err)
	}
	secondID := "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	secondURL := "https://github.com/acme/foo/issues/124"
	record["id"] = secondID
	item := record["work_item"].(map[string]any)
	item["id"], item["url"], item["title"] = "url:"+secondURL, secondURL, "Other task title"
	second, _ := json.Marshal(record)
	if err := os.WriteFile(monthly, append(original, append(second, '\n')...), 0600); err != nil {
		t.Fatal(err)
	}
	index, _ := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{syntheticTimeURL: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{syntheticTimeID}}, secondURL: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{secondID}}}})
	if err := os.WriteFile(filepath.Join(dir, ".clockoli", "tasks.json"), index, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	dbpath := filepath.Join(private, "activity.sqlite")
	store, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: dbpath, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	codex := filepath.Join(t.TempDir(), "codex.jsonl")
	codexMeta := `{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}` + "\n"
	codexUser := `{"type":"response_item","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix both task title workflows"}]}}` + "\n"
	if err := os.WriteFile(codex, []byte(codexMeta+codexUser), 0600); err != nil {
		t.Fatal(err)
	}
	hermes := filepath.Join(t.TempDir(), "hermes.sqlite")
	native, err := sql.Open("sqlite", hermes)
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	for _, q := range []string{
		`CREATE TABLE sessions(id TEXT PRIMARY KEY, source TEXT, created_source TEXT, parent_session_id TEXT, end_reason TEXT, model_config TEXT, origin_json TEXT, started_at REAL, ended_at REAL, last_activity_at REAL, input_tokens INTEGER, cache_write_tokens INTEGER, cache_read_tokens INTEGER, output_tokens INTEGER, reasoning_tokens INTEGER)`,
		`CREATE TABLE messages(id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT, display_kind TEXT, message_uid TEXT, _compressed_summary INTEGER)`,
		`INSERT INTO sessions(id,source,created_source) VALUES('root','cli','cli')`,
	} {
		if _, err := native.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	steer := "[OUT-OF-BAND USER MESSAGE — a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]\nFix both task title workflows\n[/OUT-OF-BAND USER MESSAGE]"
	if _, err := native.Exec(`INSERT INTO messages VALUES(1,'root','user',1787732402,?,'steer','uid-one',0)`, steer); err != nil {
		t.Fatal(err)
	}
	precollect, err := activitystore.OpenExistingWritable(context.Background(), activitystore.Options{DBPath: dbpath, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	canonicalCodex, err := filepath.EvalSymlinks(codex)
	if err != nil {
		t.Fatal(err)
	}
	canonicalHermes, err := filepath.EvalSymlinks(hermes)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []ai.LocalActivitySource{{Harness: "codex", Type: "jsonl", Path: canonicalCodex}, {Harness: "hermes", Type: "sqlite", Path: canonicalHermes}} {
		var outcome activitycollect.Outcome
		if src.Harness == "hermes" {
			outcome, err = activitycollect.CollectHermes(context.Background(), precollect, src)
		} else {
			outcome, err = activitycollect.Collect(context.Background(), precollect, src)
		}
		if err != nil || outcome.Status != "complete" {
			t.Fatalf("precollect %s: %+v %v", src.Harness, outcome, err)
		}
	}
	if err := precollect.Close(); err != nil {
		t.Fatal(err)
	}
	base := []string{"attribution", "reconcile", "--db", dbpath, "--directory", dir, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	codexArgs := append(append([]string{}, base...), "--source", codex)
	hermesArgs := append(append([]string{}, base...), "--source", hermes, "--harness", "hermes")
	matcher := &multiSourceMeteredProvider{}
	previous := reconciliationTestRunner
	reconciliationTestRunner = matcher
	defer func() { reconciliationTestRunner = previous }()
	run := func(args []string) (int, map[string]any) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(args, &out, &diag)
		if strings.Contains(out.String()+diag.String(), "task title") || strings.Contains(out.String()+diag.String(), codex) || strings.Contains(out.String()+diag.String(), hermes) {
			t.Fatal("private output")
		}
		var r map[string]any
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatalf("report: %d %s %s: %v", code, out.String(), diag.String(), err)
		}
		return code, r
	}
	inspect := func(wantCodex, wantHermes, wantCalls, wantCodexObs int) {
		t.Helper()
		s, err := activitystore.OpenExisting(context.Background(), activitystore.Options{DBPath: dbpath, ConfigDir: private})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		canonicalCodex, err := filepath.EvalSymlinks(codex)
		if err != nil {
			t.Fatal(err)
		}
		canonicalHermes, err := filepath.EvalSymlinks(hermes)
		if err != nil {
			t.Fatal(err)
		}
		cID, _ := s.SourceID("codex", "jsonl", canonicalCodex)
		hID, _ := s.SourceID("hermes", "sqlite", canonicalHermes)
		scope := s.ScopedID("clockoli-time-scope", "local:fixture", "tester", "human", "github:123")
		decisions, atLimit, err := s.ListReconciliationDecisions(context.Background(), scope, 100)
		if err != nil || atLimit {
			t.Fatalf("decisions: %v %v", atLimit, err)
		}
		counts := map[string]int{}
		for _, d := range decisions {
			counts[d.SourceID]++
			if len(d.Links) != 1 || d.Outcome != "linked" {
				t.Fatalf("link: %+v", d)
			}
		}
		if counts[cID] != wantCodex || counts[hID] != wantHermes || matcher.calls != wantCalls {
			t.Fatalf("source decisions %d/%d calls %d; want %d/%d/%d", counts[cID], counts[hID], matcher.calls, wantCodex, wantHermes, wantCalls)
		}
		usage, err := s.AttributionUsageTotal(context.Background())
		if err != nil || usage != int64(wantCalls*10) {
			t.Fatalf("unexpected usage: %d %v (calls=%d)", usage, err, wantCalls)
		}
		read, err := sql.Open("sqlite", "file:"+dbpath+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer read.Close()
		for id, want := range map[string]int{cID: wantCodexObs, hID: 1} {
			var count int
			if err := read.QueryRow(`SELECT count(*) FROM observations WHERE source_id=? AND kind='message' AND role='user'`, id).Scan(&count); err != nil || count != want {
				t.Fatalf("source observation count %d want %d: %v", count, want, err)
			}
		}
		var invocationRows int
		if err := read.QueryRow(`SELECT count(*) FROM attribution_usage`).Scan(&invocationRows); err != nil || invocationRows != wantCalls {
			t.Fatalf("invocation count %d want %d: %v", invocationRows, wantCalls, err)
		}
		var linked int
		if err := read.QueryRow(`SELECT count(*) FROM reconciliation_links WHERE decision_id IN (SELECT id FROM reconciliation_decisions WHERE source_id=?)`, hID).Scan(&linked); err != nil || linked != wantHermes {
			t.Fatalf("other-source links %d want %d: %v", linked, wantHermes, err)
		}

	}
	if code, r := run(codexArgs); code == 0 || r["reason"] != "invalidation_conflict" || matcher.calls != 1 {
		t.Fatalf("first source: %d %+v calls=%d", code, r, matcher.calls)
	}
	inspect(2, 0, 1, 1)
	if code, r := run(hermesArgs); code != 0 || r["state"] != "complete" {
		t.Fatalf("second source: %d %+v", code, r)
	}
	inspect(2, 2, 2, 1)
	if code, r := run(codexArgs); code != 0 || r["cached"] != float64(2) {
		t.Fatalf("replay: %d %+v", code, r)
	}
	inspect(2, 2, 2, 1)
	if err := os.WriteFile(codex, []byte(codexMeta+strings.Replace(codexUser, "Fix both task title workflows", "Fix both task title workflows revised", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if code, r := run(codexArgs); code != 0 || r["state"] != "complete" {
		t.Fatalf("source edit: %d %+v", code, r)
	}
	inspect(2, 2, 3, 1)
	if code, r := run(hermesArgs); code != 0 || r["cached"] != float64(2) {
		t.Fatalf("other source replay: %d %+v", code, r)
	}
	inspect(2, 2, 3, 1)
	if err := os.WriteFile(codex, []byte(codexMeta), 0600); err != nil {
		t.Fatal(err)
	}
	if code, r := run(codexArgs); code != 0 || r["state"] != "complete" {
		t.Fatalf("source delete: %d %+v", code, r)
	}
	inspect(0, 2, 3, 0)
	if code, r := run(hermesArgs); code != 0 || r["cached"] != float64(2) {
		t.Fatalf("other source after deletion: %d %+v", code, r)
	}
	inspect(0, 2, 3, 0)
}
