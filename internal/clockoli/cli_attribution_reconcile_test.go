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

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	_ "modernc.org/sqlite"
)

type publicationFailureRunner struct {
	t     *testing.T
	db    string
	calls int
}

func (p *publicationFailureRunner) Run(_ context.Context, r attributionprovider.Request) (attributionprovider.Result, error) {
	p.calls++
	if p.calls == 1 {
		conn, err := sql.Open("sqlite", p.db)
		if err != nil {
			p.t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.Exec(`CREATE TRIGGER fail_reconcile_publication BEFORE INSERT ON reconciliation_decisions BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
			p.t.Fatal(err)
		}
	}
	return attributionprovider.Result{Decision: attributionprovider.DecisionMatched, Selections: []string{r.Candidates[0].ID}, InputTokens: 7, OutputTokens: 3}, nil
}

func TestReconcileRetryAfterUsageBeforePublication(t *testing.T) {
	dir := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	source := filepath.Join(t.TempDir(), "synthetic.jsonl")
	content := `{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}` + "\n" + `{"type":"response_item","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title"}]}}` + "\n"
	if err := os.WriteFile(source, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	runner := &publicationFailureRunner{t: t, db: db}
	old := reconciliationTestRunner
	reconciliationTestRunner = runner
	defer func() { reconciliationTestRunner = old }()
	call := func() (int, reconciliationReport) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(args, &out, &diag)
		if strings.Contains(out.String()+diag.String(), "Fix private") || strings.Contains(out.String()+diag.String(), source) {
			t.Fatal("private output")
		}
		var report reconciliationReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return code, report
	}
	if code, r := call(); code == 0 || r.Reason != "publication_conflict" || runner.calls != 1 {
		t.Fatalf("injection: code=%d report=%+v calls=%d", code, r, runner.calls)
	}
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := conn.QueryRow(`SELECT count(*) FROM attribution_usage`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("usage after failure: rows=%d err=%v", rows, err)
	}
	if _, err := conn.Exec(`DROP TRIGGER fail_reconcile_publication`); err != nil {
		t.Fatal(err)
	}
	if code, r := call(); code != 0 || r.Decisions != 1 || runner.calls != 1 {
		t.Fatalf("retry: code=%d report=%+v calls=%d", code, r, runner.calls)
	}
	if err := conn.QueryRow(`SELECT count(*) FROM attribution_usage`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("usage after retry: rows=%d err=%v", rows, err)
	}
	if code, r := call(); code != 0 || r.Cached != 1 || runner.calls != 1 {
		t.Fatalf("cached: code=%d report=%+v calls=%d", code, r, runner.calls)
	}
	// A changed direct-user source must not reuse the old invocation.
	changed := `{"type":"response_item","timestamp":"2026-08-26T08:20:04Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title again"}]}}` + "\n"
	if err := os.WriteFile(source, []byte(content+changed), 0600); err != nil {
		t.Fatal(err)
	}
	if code, r := call(); code != 0 || runner.calls != 3 || r.Calls != 2 {
		t.Fatalf("changed source: code=%d report=%+v calls=%d", code, r, runner.calls)
	}
	if err := conn.QueryRow(`SELECT count(*) FROM attribution_usage`).Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("distinct calls must have distinct usage: rows=%d err=%v", rows, err)
	}
	conn.Close()
	for _, path := range []string{db, db + "-wal"} {
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte("Fix private task title")) {
			t.Fatal("raw text persisted")
		}
	}
}

type matchAllSynthetic struct{ calls int }

func (p *matchAllSynthetic) Run(_ context.Context, r attributionprovider.Request) (attributionprovider.Result, error) {
	p.calls++
	if !r.Consent || len(r.Candidates) != 2 || !strings.Contains(r.Activity, "task title") {
		return attributionprovider.Result{}, attributionprovider.ErrInvalidRequest
	}
	selections := []string{r.Candidates[0].ID, r.Candidates[1].ID}
	return attributionprovider.Result{Decision: attributionprovider.DecisionMatched, Selections: selections}, nil
}

func TestReconcileObservationsPageBeyondOneHundred(t *testing.T) {
	dir := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	store, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: db, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	source := filepath.Join(t.TempDir(), "bounded.jsonl")
	meta := `{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}` + "\n"
	user := `{"type":"response_item","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title"}]}}` + "\n"
	if err := os.WriteFile(source, []byte(meta+strings.Repeat(user, 101)), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	provider := &attributionprovider.TestProvider{}
	old := reconciliationTestRunner
	reconciliationTestRunner = provider
	defer func() { reconciliationTestRunner = old }()
	var out, diag bytes.Buffer
	code := Run(args, &out, &diag)
	if code != 0 || !strings.Contains(out.String(), `"decisions":101`) || provider.Invocations() != 101 {
		t.Fatalf("pagination: %d %s calls=%d", code, out.String(), provider.Invocations())
	}
	if strings.Contains(out.String()+diag.String(), source) || strings.Contains(out.String()+diag.String(), "Fix private") {
		t.Fatal("private bound output")
	}
	out.Reset()
	diag.Reset()
	preview := []string{"attribution", "preview", "--db", db, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123"}
	if code := Run(preview, &out, &diag); code != 0 || !strings.Contains(out.String(), `"state":"partial"`) || !strings.Contains(out.String(), `"at_limit":true`) {
		t.Fatalf("bounded preview silently appeared complete: %d %s", code, out.String())
	}
}

func TestReconcileMultiTaskFailureOrdering(t *testing.T) {
	dir := timeExport(t)
	monthly := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
	data, err := os.ReadFile(monthly)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err = json.Unmarshal(bytes.TrimSpace(data), &record); err != nil {
		t.Fatal(err)
	}
	url2 := "https://github.com/acme/foo/issues/124"
	id2 := "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	record["id"] = id2
	item := record["work_item"].(map[string]any)
	item["id"] = "url:" + url2
	item["url"] = url2
	item["title"] = "Other task title"
	second, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(monthly, append(data, append(second, '\n')...), 0600); err != nil {
		t.Fatal(err)
	}
	index, err := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{syntheticTimeURL: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{syntheticTimeID}}, url2: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{id2}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, ".clockoli", "tasks.json"), index, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "private")
	if err = os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	store, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: db, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	source := filepath.Join(t.TempDir(), "codex.jsonl")
	content := `{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}` + "\n" + `{"type":"response_item","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix both task title workflows"}]}}` + "\n"
	if err = os.WriteFile(source, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	preview := []string{"attribution", "preview", "--db", db, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123"}
	old := reconciliationTestRunner
	defer func() { reconciliationTestRunner = old }()
	call := func(a []string) (int, string) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(a, &out, &diag)
		if strings.Contains(out.String()+diag.String(), url2) || strings.Contains(out.String()+diag.String(), "task title") || strings.Contains(out.String()+diag.String(), source) {
			t.Fatal("private output")
		}
		return code, out.String()
	}
	reconciliationTestRunner = &attributionprovider.TestProvider{Failure: context.Canceled}
	if code, out := call(args); code == 0 || !strings.Contains(out, `"reason":"provider_rejected_or_failed"`) {
		t.Fatalf("expected partial: %d %s", code, out)
	}
	if code, out := call(preview); code != 0 || !strings.Contains(out, `"decisions":0`) {
		t.Fatalf("failure published: %d %s", code, out)
	}
	matcher := &matchAllSynthetic{}
	reconciliationTestRunner = matcher
	if code, out := call(args); code != 0 || !strings.Contains(out, `"decisions":2`) || matcher.calls != 1 {
		t.Fatalf("multi-task: %d %s calls=%d", code, out, matcher.calls)
	}
	if code, out := call(preview); code != 0 || !strings.Contains(out, `"decisions":2`) || !strings.Contains(out, `"abstained":0`) {
		t.Fatalf("preview: %d %s", code, out)
	}
	if code, out := call(args); code != 0 || !strings.Contains(out, `"cached":2`) || matcher.calls != 1 {
		t.Fatalf("cache: %d %s calls=%d", code, out, matcher.calls)
	}
	graphPath := filepath.Join(t.TempDir(), "relationships.json")
	graph := `{"edges":[{"from_url":"` + syntheticTimeURL + `","to_url":"` + url2 + `","type":"references","source":"github","verified":true,"observed_ms":1787732400000,"strength":0.5}]}`
	if err := os.WriteFile(graphPath, []byte(graph), 0600); err != nil {
		t.Fatal(err)
	}
	graphArgs := append(append([]string{}, args...), "--relationships", graphPath)
	if code, out := call(graphArgs); code != 0 || !strings.Contains(out, `"graph":"offline_edges_loaded_no_exact_anchor"`) || matcher.calls != 2 {
		t.Fatalf("graph revision: %d %s calls=%d", code, out, matcher.calls)
	}
	if code, out := call(graphArgs); code != 0 || !strings.Contains(out, `"cached":2`) || matcher.calls != 2 {
		t.Fatalf("graph cache: %d %s calls=%d", code, out, matcher.calls)
	}
	// The source issue is exact, the linked issue has independent lexical
	// evidence, and the directed edge may boost it without assigning it.
	direct := `{"type":"response_item","timestamp":"2026-08-26T08:20:05Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix ` + syntheticTimeURL + ` and adjust Other task title"}]}}` + "\n"
	if err := os.WriteFile(source, append([]byte(content), []byte(direct)...), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out := call(graphArgs); code != 0 || !strings.Contains(out, `"graph":"offline_edges_traversed"`) || matcher.calls != 3 {
		t.Fatalf("graph traversal: %d %s calls=%d", code, out, matcher.calls)
	}
	changedGraph := strings.Replace(graph, `"strength":0.5`, `"strength":0.7`, 1)
	if err := os.WriteFile(graphPath, []byte(changedGraph), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out := call(graphArgs); code != 0 || matcher.calls != 4 {
		t.Fatalf("graph-only edit reused stale decisions: %d %s calls=%d", code, out, matcher.calls)
	}
	if code, out := call(graphArgs); code != 0 || !strings.Contains(out, `"cached":4`) || matcher.calls != 4 {
		t.Fatalf("changed graph cache: %d %s calls=%d", code, out, matcher.calls)
	}
	if err := os.WriteFile(graphPath, []byte(strings.Replace(changedGraph, `"source":"github"`, `"source":"untrusted"`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out := call(graphArgs); code == 0 || !strings.Contains(out, `"reason":"invalid_relationships"`) || matcher.calls != 4 {
		t.Fatalf("invalid graph accepted: %d %s calls=%d", code, out, matcher.calls)
	}
	for _, path := range []string{db, db + "-wal"} {
		b, e := os.ReadFile(path)
		if e == nil && (bytes.Contains(b, []byte("Other task title")) || bytes.Contains(b, []byte("Fix both task title workflows"))) {
			t.Fatal("plaintext persisted")
		}
	}
}

func TestReconcileSyntheticEndToEndRestartAndCache(t *testing.T) {
	dir := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	source := filepath.Join(t.TempDir(), "synthetic.jsonl")
	lines := []string{`{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}`, `{"type":"event_msg","timestamp":"2026-08-26T08:20:01Z","payload":{"type":"task_started","turn_id":"turn"}}`, `{"type":"response_item","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title"}]}}`, `{"type":"event_msg","timestamp":"2026-08-26T08:20:03Z","payload":{"type":"task_complete","turn_id":"turn"}}`}
	if err := os.WriteFile(source, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	provider := &attributionprovider.TestProvider{}
	old := reconciliationTestRunner
	reconciliationTestRunner = provider
	defer func() { reconciliationTestRunner = old }()
	call := func(a []string) (int, map[string]any) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(a, &out, &diag)
		if strings.Contains(out.String()+diag.String(), "PRIVATE-CANARY") || strings.Contains(out.String()+diag.String(), syntheticTimeURL) || strings.Contains(out.String()+diag.String(), source) || strings.Contains(out.String()+diag.String(), dir) || strings.Contains(out.String()+diag.String(), "Fix private") {
			t.Fatalf("private CLI output: %q %q", out.String(), diag.String())
		}
		var result map[string]any
		if out.Len() > 0 && json.Unmarshal(out.Bytes(), &result) != nil {
			t.Fatalf("invalid JSON %q %q", out.String(), diag.String())
		}
		return code, result
	}
	if code, r := call(args); code != 0 || r["state"] != "complete" || provider.Invocations() != 1 {
		t.Fatalf("initial: %d %+v calls=%d", code, r, provider.Invocations())
	}
	opened, err := activitystore.OpenExisting(context.Background(), activitystore.Options{DBPath: db, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	queue, err := opened.ListTimeInvalidations(context.Background(), 100)
	opened.Close()
	if err != nil || len(queue) != 0 {
		t.Fatal("successfully reconciled time invalidations remain pending")
	}
	if code, r := call(args); code != 0 || provider.Invocations() != 1 || r["cached"] != float64(1) {
		t.Fatalf("replay: %d %+v calls=%d", code, r, provider.Invocations())
	}
	reconciliationTestRunner = &attributionprovider.TestProvider{Failure: context.Canceled}
	if code, r := call(args); code != 0 || r["cached"] != float64(1) {
		t.Fatalf("restart: %d %+v", code, r)
	}
	preview := []string{"attribution", "preview", "--db", db, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123"}
	if code, r := call(preview); code != 0 || r["abstained"] != float64(1) {
		t.Fatalf("preview: %d %+v", code, r)
	}
	explain := append([]string{}, preview...)
	explain[1] = "explain"
	if code, r := call(explain); code != 0 || r["abstained"] != float64(1) {
		t.Fatalf("explain: %d %+v", code, r)
	}
	if err := os.WriteFile(source, []byte(strings.Join(append(lines, `{"type":"response_item","timestamp":"2026-08-26T08:20:04Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title again"}]}}`), "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reconciliationTestRunner = &attributionprovider.TestProvider{}
	if code, r := call(args); code != 0 || r["decisions"] != float64(2) {
		t.Fatalf("changed source: %d %+v", code, r)
	}
	if code, r := call(preview); code != 0 || r["abstained"] != float64(2) {
		t.Fatalf("replacement preview: %d %+v", code, r)
	}
	if err := os.WriteFile(source, []byte("not-json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, r := call(args); code == 0 || r["state"] != "partial" {
		t.Fatalf("malformed source: %d %+v", code, r)
	}
	if code, r := call(preview); code != 0 || r["abstained"] != float64(2) {
		t.Fatalf("failed scan altered decisions: %d %+v", code, r)
	}
	if code, _ := call(append(append([]string{}, args...), "--provider", "codex")); code == 0 {
		t.Fatal("real provider enabled")
	}
}

func TestReconcileExactBeforeTimeIntervalWithoutProvider(t *testing.T) {
	dir := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	source := filepath.Join(t.TempDir(), "direct.jsonl")
	lines := []string{`{"type":"session_meta","timestamp":"2026-08-26T07:20:00Z","payload":{"id":"session","source":"cli"}}`, `{"type":"response_item","timestamp":"2026-08-26T07:20:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix ` + syntheticTimeURL + `"}]}}`, `{"type":"response_item","timestamp":"2026-08-26T07:20:03Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Unrelated weather walk"}]}}`}
	if err := os.WriteFile(source, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	old := reconciliationTestRunner
	provider := &attributionprovider.TestProvider{Failure: context.Canceled}
	reconciliationTestRunner = provider
	defer func() { reconciliationTestRunner = old }()
	var out, diag bytes.Buffer
	if code := Run(args, &out, &diag); code != 0 || provider.Invocations() != 0 || !strings.Contains(out.String(), `"decisions":2`) || strings.Contains(out.String()+diag.String(), syntheticTimeURL) {
		t.Fatalf("exact pre-interval: code=%d report=%s", code, out.String())
	}
	preview := []string{"attribution", "preview", "--db", db, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123"}
	out.Reset()
	diag.Reset()
	if code := Run(preview, &out, &diag); code != 0 || !strings.Contains(out.String(), `"decisions":2`) || !strings.Contains(out.String(), `"abstained":1`) {
		t.Fatalf("pre-interval prediction missing: code=%d report=%s", code, out.String())
	}
}
