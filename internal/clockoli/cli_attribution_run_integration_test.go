package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestAttributionRunMultiTaskAbstentionAndReplay(t *testing.T) {
	export := timeExport(t)
	month := filepath.Join(export, "times", "2026-08", "tester.jsonl")
	first, err := os.ReadFile(month)
	if err != nil {
		t.Fatal(err)
	}
	var second map[string]any
	if json.Unmarshal(bytes.TrimSpace(first), &second) != nil {
		t.Fatal("invalid synthetic export")
	}
	secondURL := "https://github.com/acme/foo/issues/124"
	second["id"] = "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	second["work_item"] = map[string]any{"kind": "github_issue", "id": "url:" + secondURL, "url": secondURL, "title": "Second private task"}
	second["activity"] = map[string]any{"state": "completed", "started_at": "2026-08-26T09:45:00.000Z", "ended_at": "2026-08-26T10:15:00.000Z", "local_date": "2026-08-26", "timezone": "Europe/Berlin"}
	s, _ := json.Marshal(second)
	if err := os.WriteFile(month, append(first, append(s, '\n')...), 0600); err != nil {
		t.Fatal(err)
	}
	index, _ := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{syntheticTimeURL: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{syntheticTimeID}}, secondURL: map[string]any{"totalSeconds": 1800, "sessionCount": 1, "recordIds": []string{second["id"].(string)}}}})
	if err := os.WriteFile(filepath.Join(export, ".clockoli", "tasks.json"), index, 0600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) string {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	journal := put("codex.jsonl", `{"type":"session_meta","timestamp":"2026-11-20T00:00:00Z","payload":{"id":"synthetic","source":"cli","git":{"repository_url":"https://github.com/acme/foo.git"}}}`+"\n"+`{"type":"response_item","timestamp":"2026-11-20T00:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title and second private task in foo"}]}}`+"\n"+`{"type":"response_item","timestamp":"2026-11-20T00:00:04Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review second private task in foo"}]}}`+"\n")
	inventory, _ := json.Marshal(map[string]any{"C1": map[string]any{"agent": "codex", "source_path": journal}})
	selected := put("map.json", string(inventory))
	cache := filepath.Join(root, "cache")
	storeDir := filepath.Join(root, "store")
	for _, dir := range []string{cache, storeDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	db := filepath.Join(storeDir, "activity.sqlite")
	base := []string{"attribution", "run", "--db", db, "--directory", export, "--source-map", selected, "--identity-key", put("identity.key", "synthetic-identity-key"), "--alias-key", put("alias.key", "synthetic-alias-key"), "--graph", put("graph.json", `{"nodes":[],"edges":[]}`), "--cache-root", cache, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--cohort-start-utc", "2026-08-25T00:00:00.000Z", "--cutoff-utc", "2026-12-02T00:00:00.000Z", "--complete", "--attest-unfiltered"}
	var out, diag bytes.Buffer
	review := append(append([]string(nil), base...), "--provider", "codex", "--codex-executable", filepath.Join(t.TempDir(), "never-execute"), "--codex-model", "synthetic-model", "--ack-codex-read-only-risk")
	if code := Run(review, &out, &diag); code != 1 || !strings.Contains(out.String(), `"state":"review_required"`) {
		t.Fatalf("synthetic preparation code=%d state=%q diag=%q", code, out.String(), diag.String())
	}
	files, err := filepath.Glob(filepath.Join(cache, "*", "port", "batch", "provider-input-draft-v4.json"))
	if err != nil || len(files) != 1 {
		t.Fatal("expected one create-once draft")
	}
	draft, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Cases []struct {
			ID      string   `json:"case_id"`
			Options []string `json:"task_options"`
		} `json:"cases"`
	}
	if json.Unmarshal(draft, &cases) != nil || len(cases.Cases) < 2 {
		t.Fatal("expected two model cases")
	}
	multitask := false
	results := make([]map[string]any, 0, len(cases.Cases))
	for _, c := range cases.Cases {
		selected := []string{}
		confidence, reason := "abstain", "insufficient"
		if len(c.Options) >= 2 && !multitask {
			selected = append(selected, c.Options...)
			confidence, reason = "high", "contextual_work"
			multitask = true
		}
		results = append(results, map[string]any{"case_id": c.ID, "selected_task_ids": selected, "confidence": confidence, "reason_code": reason})
	}
	if !multitask {
		t.Fatal("two task options were never offered in one activity")
	}
	response, _ := json.Marshal(map[string]any{"results": results})
	fixture := put("response.json", string(response))
	args := append(append([]string(nil), base...), "--provider", "test", "--test-response", fixture)
	out.Reset()
	diag.Reset()
	gateCalled := false
	if code := runAttributionRunScopedChecked(args[2:], &out, &diag, false, func() error {
		gateCalled = true
		return errors.New("synthetic source changed before publication")
	}); code != 1 || !gateCalled || !strings.Contains(out.String(), `"state":"partial"`) {
		t.Fatalf("blocked publication: code=%d gate=%t out=%q diag=%q", code, gateCalled, out.String(), diag.String())
	}
	before, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	var retainedUsage, pendingUsage, prematureChoices, prematurePublications int
	err = before.QueryRow(`SELECT count(*), count(*) FILTER (WHERE NOT EXISTS (SELECT 1 FROM attribution_predictions WHERE invocation_id=attribution_usage.id)) FROM attribution_usage WHERE model_id='synthetic-test'`).Scan(&retainedUsage, &pendingUsage)
	if err == nil {
		err = before.QueryRow(`SELECT count(*) FROM attribution_predictions WHERE model_id='synthetic-test'`).Scan(&prematureChoices)
	}
	if err == nil {
		err = before.QueryRow(`SELECT count(*) FROM reconciliation_publications WHERE model_id='synthetic-test'`).Scan(&prematurePublications)
	}
	before.Close()
	if err != nil || retainedUsage != 1 || pendingUsage != 1 || prematureChoices != 0 || prematurePublications != 0 {
		t.Fatalf("blocked response provenance: usage=%d pending=%d choices=%d publication=%d err=%v", retainedUsage, pendingUsage, prematureChoices, prematurePublications, err)
	}
	// The physical gate must also run after decision translation, immediately
	// before the database write, not just after the provider has returned.
	out.Reset()
	diag.Reset()
	gateChecks := 0
	if code := runAttributionRunScopedChecked(args[2:], &out, &diag, false, func() error {
		gateChecks++
		if gateChecks == 1 {
			return nil // source changes while the prepared result is translated
		}
		return errors.New("synthetic source changed before database write")
	}); code != 1 || gateChecks != 2 || !strings.Contains(out.String(), `"state":"partial"`) {
		t.Fatalf("write-boundary guard: code=%d checks=%d out=%q diag=%q", code, gateChecks, out.String(), diag.String())
	}
	before, err = sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	err = before.QueryRow(`SELECT count(*) FROM reconciliation_publications WHERE model_id='synthetic-test'`).Scan(&prematurePublications)
	if err == nil {
		err = before.QueryRow(`SELECT count(*) FROM attribution_predictions WHERE model_id='synthetic-test'`).Scan(&prematureChoices)
	}
	before.Close()
	if err != nil || prematurePublications != 0 || prematureChoices != 0 {
		t.Fatalf("late rejection published %d decisions or %d choices: %v", prematurePublications, prematureChoices, err)
	}
	{
		// A task revision race after the paid result must leave usage pending
		// and never save an obsolete choice, even when physical files are stable.
		mutate, err := sql.Open("sqlite", db)
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		diag.Reset()
		checks := 0
		code := runAttributionRunScopedChecked(args[2:], &out, &diag, false, func() error {
			checks++
			if checks == 1 {
				_, err := mutate.Exec(`UPDATE attribution_tasks SET revision=revision+1`)
				return err
			}
			return nil
		})
		if code != 1 || checks == 0 || !strings.Contains(out.String(), `"state":"partial"`) {
			t.Fatalf("task revision conflict: code=%d checks=%d out=%q diag=%q", code, checks, out.String(), diag.String())
		}
		if err := mutate.QueryRow(`SELECT count(*) FROM attribution_predictions WHERE model_id='synthetic-test'`).Scan(&prematureChoices); err != nil || prematureChoices != 0 {
			t.Fatalf("task conflict saved choices=%d err=%v", prematureChoices, err)
		}
		if err := mutate.QueryRow(`SELECT count(*) FROM attribution_usage WHERE model_id='synthetic-test'`).Scan(&retainedUsage); err != nil || retainedUsage != 1 {
			t.Fatalf("task conflict lost usage=%d err=%v", retainedUsage, err)
		}
		if _, err := mutate.Exec(`UPDATE attribution_tasks SET revision=revision-1`); err != nil {
			t.Fatal(err)
		}
		mutate.Close()
	}
	{
		// In the explicit advanced path there is no automatic source callback.
		// Rewrite the selected physical source after preparation, at the
		// post-provider boundary; a cursor-only publication would still succeed.
		original, err := os.ReadFile(journal)
		if err != nil {
			t.Fatal(err)
		}
		changed := bytes.Replace(original, []byte("Fix private task"), []byte("Fxx private task"), 1)
		if bytes.Equal(changed, original) || len(changed) != len(original) {
			t.Fatal("invalid same-size source rewrite fixture")
		}
		stat, err := os.Stat(journal)
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		diag.Reset()
		mutated := false
		code := runAttributionRunScopedChecked(args[2:], &out, &diag, false, func() error {
			if mutated {
				return nil
			}
			mutated = true
			if err := os.WriteFile(journal, changed, 0600); err != nil {
				return err
			}
			return os.Chtimes(journal, stat.ModTime(), stat.ModTime())
		})
		if code != 1 || !mutated || !strings.Contains(out.String(), `"state":"partial"`) {
			t.Fatalf("explicit selected-source rewrite published: code=%d mutated=%t out=%q diag=%q", code, mutated, out.String(), diag.String())
		}
		before, err = sql.Open("sqlite", db)
		if err != nil {
			t.Fatal(err)
		}
		err = before.QueryRow(`SELECT count(*) FROM reconciliation_publications WHERE model_id='synthetic-test'`).Scan(&prematurePublications)
		if err == nil {
			err = before.QueryRow(`SELECT count(*) FROM attribution_predictions WHERE model_id='synthetic-test'`).Scan(&prematureChoices)
		}
		before.Close()
		if err != nil || prematurePublications != 0 || prematureChoices != 0 {
			t.Fatalf("explicit rewrite published %d decisions or %d choices: %v", prematurePublications, prematureChoices, err)
		}
		if err := os.WriteFile(journal, original, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var firstVersions int64
	var firstPublications int
	for pass := 0; pass < 2; pass++ {
		out.Reset()
		diag.Reset()
		if code := Run(args, &out, &diag); code != 0 || !strings.Contains(out.String(), `"state":"complete"`) || !strings.Contains(out.String(), `"provider_calls":0`) {
			t.Fatalf("synthetic pass=%d code=%d out=%q diag=%q", pass, code, out.String(), diag.String())
		}
		read, err := sql.Open("sqlite", db)
		if err != nil {
			t.Fatal(err)
		}
		var versions int64
		var publications int
		err = read.QueryRow(`SELECT coalesce(sum(version),0),count(*) FROM reconciliation_publications WHERE model_id='synthetic-test'`).Scan(&versions, &publications)
		read.Close()
		if err != nil || publications == 0 {
			t.Fatalf("publication versions: count=%d err=%v", publications, err)
		}
		if pass == 0 {
			firstVersions, firstPublications = versions, publications
		} else if versions != firstVersions || publications != firstPublications {
			t.Fatalf("identical replay rewrote publication generations: first=%d/%d next=%d/%d", firstPublications, firstVersions, publications, versions)
		}
	}
	store, err := activitystore.OpenExisting(context.Background(), attributionOptions(db))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	scope := store.ScopedID("clockoli-time-scope", "local:fixture", "tester", "human", "github:123")
	rows, more, err := store.ListReconciliationDecisions(context.Background(), scope, 100)
	if err != nil || more {
		t.Fatal("decisions unavailable")
	}
	linked, abstained := 0, 0
	for _, r := range rows {
		if r.Outcome == "linked" && len(r.Links) == 1 && r.Links[0] == r.TaskID {
			linked++
		}
		if r.Outcome == "abstained" {
			abstained++
		}
	}
	if linked != 2 || abstained == 0 {
		t.Fatalf("multi-task or abstention lost: linked=%d abstained=%d", linked, abstained)
	}
	var target activitystore.ReconciliationDecision
	for _, row := range rows {
		if row.Outcome == "linked" {
			target = row
			break
		}
	}
	overrideContext := store.ScopedID("port-override-v4", scope, target.EvidenceID)
	writable, err := activitystore.OpenExistingWritable(context.Background(), attributionOptions(db))
	if err != nil {
		t.Fatal(err)
	}
	for _, choice := range []string{writable.ScopedID("port-override-abstain-v4", overrideContext, target.CandidateID), target.TaskID} {
		if err := writable.SetAttributionCandidateOverride(context.Background(), overrideContext, target.CandidateID, choice); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		diag.Reset()
		if code := Run(args, &out, &diag); code != 0 || !strings.Contains(out.String(), `"provider_calls":0`) {
			t.Fatalf("manual override replay failed: code=%d out=%q diag=%q", code, out.String(), diag.String())
		}
		updated, more, err := store.ListReconciliationDecisions(context.Background(), scope, 100)
		if err != nil || more {
			t.Fatal("manual override read failed")
		}
		found := false
		for _, row := range updated {
			if row.EvidenceID == target.EvidenceID && row.TaskID == target.TaskID {
				found = true
				if choice == target.TaskID && row.Outcome != "linked" || choice != target.TaskID && row.Outcome != "abstained" {
					t.Fatal("manual override lost in normal run")
				}
			}
		}
		if !found {
			t.Fatal("manual override decision missing")
		}
	}
	if err := writable.Close(); err != nil {
		t.Fatal(err)
	}
	read, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var usage int
	var storedLinks int
	if err := read.QueryRow(`select count(*) from reconciliation_links`).Scan(&storedLinks); err != nil || storedLinks != 2 {
		t.Fatalf("multi-task edges duplicated: links=%d err=%v", storedLinks, err)
	}
	// The explicit rejected publication retained its separate validated usage
	// alongside the original batch; neither run may duplicate on replay.
	if err := read.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&usage); err != nil || usage != 2 {
		t.Fatalf("batch usage count=%d err=%v", usage, err)
	}
	// The advanced command cannot claim a completed new cohort without its
	// normal empty-set publication path; earlier decisions must stay intact.
	noCohort := append([]string(nil), args...)
	for i, arg := range noCohort {
		if arg == "--cohort-start-utc" {
			noCohort[i+1] = "2026-12-03T00:00:00.000Z"
		}
		if arg == "--cutoff-utc" {
			noCohort[i+1] = "2026-12-04T00:00:00.000Z"
		}
	}
	out.Reset()
	diag.Reset()
	if code := Run(noCohort, &out, &diag); code != 1 || !strings.Contains(out.String(), `"state":"partial"`) || !strings.Contains(out.String(), `"provider_calls":0`) {
		t.Fatalf("advanced empty cohort falsely complete: code=%d out=%q diag=%q", code, out.String(), diag.String())
	}
	var preserved int
	if err := read.QueryRow(`select count(*) from reconciliation_decisions where model_id='synthetic-test'`).Scan(&preserved); err != nil || preserved == 0 {
		t.Fatalf("advanced empty cohort lost prior decisions: count=%d err=%v", preserved, err)
	}
	// A newly selected source with more cases than the durable store permits
	// must be rejected before the Codex executable can be invoked.
	appendTo, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 130; i++ {
		line := `{"type":"response_item","timestamp":"2026-11-20T00:10:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title and second private task in foo"}]}}` + "\n"
		if _, err := appendTo.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	if err := appendTo.Close(); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := Run(review, &out, &diag); code != 1 || !strings.Contains(out.String(), `"provider_calls":0`) || !strings.Contains(diag.String(), "durable batch capacity") {
		t.Fatalf("oversized batch reached inference: code=%d out=%q diag=%q", code, out.String(), diag.String())
	}
	// Retire every previous offer without deleting the still-collected source.
	// A zero-case run must publish empty sets, not short-circuit as complete.
	var retitled [][]byte
	for _, line := range bytes.Split(bytes.TrimSpace(append(first, append(s, '\n')...)), []byte{'\n'}) {
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		work := record["work_item"].(map[string]any)
		work["title"] = "Opaque qzxw metric"
		work["description"] = ""
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		retitled = append(retitled, raw)
	}
	if err := os.WriteFile(month, append(bytes.Join(retitled, []byte{'\n'}), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	code := Run(args, &out, &diag)
	if code != 0 || !strings.Contains(out.String(), `"provider_cases":0`) {
		t.Fatalf("no-offer fixture not complete: code=%d out=%q diag=%q", code, out.String(), diag.String())
	}
	var remaining int
	if err := read.QueryRow(`select count(*) from reconciliation_decisions where model_id='synthetic-test'`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("zero-offer run retained %d derived rows: %v", remaining, err)
	}
	if err := read.QueryRow(`select count(*) from reconciliation_publications where model_id='synthetic-test' and row_count<>0`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("zero-offer run retained %d nonempty candidate-set generations: %v", remaining, err)
	}
}
