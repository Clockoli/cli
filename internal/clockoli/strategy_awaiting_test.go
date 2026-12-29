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
)

func TestStrategyDAwaitingTaskThenLaterAssignment(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(root, "snapshot")
	bridge := filepath.Join(in, "bridge")
	nonce := strings.Repeat("b", 32)
	dir := filepath.Join(bridge, nonce)
	put := func(path string, raw []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	export := timeExport(t)
	index, err := os.ReadFile(filepath.Join(export, ".clockoli/tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := os.ReadFile(filepath.Join(export, "times/2026-08/tester.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	seal := func(tasks, timeRows []byte) {
		t.Helper()
		files := map[string][]byte{".clockoli/tasks.json": tasks, "times/2026-08/tester.jsonl": timeRows}
		hashes := map[string]string{}
		for name, b := range files {
			put(filepath.Join(dir, name), b)
			hashes[name] = sumD(b)
		}
		manifest, _ := json.Marshal(map[string]any{"version": 1, "nonce": nonce, "repository": map[string]any{"id": 42, "branch": "clockoli/users/7", "headSha": strings.Repeat("a", 40), "storageLogin": "tester"}, "actors": []any{map[string]any{"kind": "human", "id": "github:123", "name": "tester"}}, "files": hashes})
		manifest = append(manifest, '\n')
		put(filepath.Join(bridge, nonce+".manifest.json"), manifest)
		marker, _ := json.Marshal(map[string]any{"version": 1, "nonce": nonce, "manifestSha256": sumD(manifest)})
		put(filepath.Join(bridge, nonce+".complete.json"), append(marker, '\n'))
	}
	put(filepath.Join(in, "claude/projects/test/session.jsonl"), []byte(`{"type":"user","sessionId":"abc","timestamp":"2026-08-25T12:00:00Z","message":{"role":"user","content":"Plan the work"}}`+"\n"+`{"type":"user","sessionId":"abc","timestamp":"2026-08-26T12:00:00Z","message":{"role":"user","content":"Continue the work"}}`+"\n"))
	// A prior, unrelated record proves the actor and scope, while the new
	// instruction's task has no human time record in this snapshot yet.
	prior := func(b []byte) []byte {
		b = bytes.ReplaceAll(b, []byte(syntheticTimeURL), []byte("https://github.com/example/other/issues/7"))
		b = bytes.ReplaceAll(b, []byte(syntheticTimeID), []byte("01K3X7Q8N8F4J7R2JQZ5AKP1ME"))
		return bytes.ReplaceAll(b, []byte("2026-08-26"), []byte("2026-08-25"))
	}
	seal(prior(index), prior(entry))
	run := func(name string, extra ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		args := append([]string{"attribution", "replay", "--from", "2026-08-26", "--to", "2026-08-27", "--snapshot", in, "--out", filepath.Join(root, name)}, extra...)
		if code := Run(args, &out, &diag); code != 0 {
			t.Fatalf("%s failed: %d %s", name, code, diag.String())
		}
		return out.String()
	}
	if log := run("pending", "--codex-model", "synthetic-model"); !strings.Contains(log, "evaluated=1 packets=0") {
		t.Fatal("missing pending instruction", log)
	}
	pending := filepath.Join(root, "pending")
	var events map[string]struct{ Evidence string }
	b, err := os.ReadFile(filepath.Join(pending, "events.json"))
	if err != nil || json.Unmarshal(b, &events) != nil || events["Q1"].Evidence == "" {
		t.Fatal("native identity missing", err)
	}
	var ownership map[string]string
	b, err = os.ReadFile(filepath.Join(pending, "ownership.json"))
	if err != nil || json.Unmarshal(b, &ownership) != nil || ownership["Q1"] != "awaiting_task" {
		t.Fatal("pending status missing", err)
	}
	store, err := activitystore.Open(context.Background(), attributionOptions(filepath.Join(pending, "activity.sqlite")))
	if err != nil {
		t.Fatal("pending state did not survive process restart", err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(pending, "activity.sqlite")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var scope, evidence, contextID string
	if err := db.QueryRow(`SELECT scope_id,evidence_id,context_id FROM reconciliation_publications WHERE semantic_state='awaiting_task'`).Scan(&scope, &evidence, &contextID); err != nil {
		t.Fatal(err)
	}
	if state, err := store.ReconciliationSemanticState(context.Background(), scope, evidence, contextID); err != nil || state != "awaiting_task" {
		t.Fatal("pending state lost", state, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var calls, links int
	if err := db.QueryRow(`SELECT count(*) FROM attribution_usage`).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM reconciliation_links`).Scan(&links); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if calls != 0 || links != 0 {
		t.Fatal("pending work used inference or fabricated links", calls, links)
	}
	seal(index, entry)
	if log := run("ready"); !strings.Contains(log, "evaluated=1 packets=1") {
		t.Fatal("new task did not reopen request", log)
	}
	receipt := filepath.Join(root, "ready", "0")
	response := []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[]}]}`)
	quoted, _ := json.Marshal(string(response))
	stream := []byte(`{"type":"thread.started"}` + "\n" + `{"type":"turn.started"}` + "\n" + `{"type":"item.completed","item":{"type":"agent_message","text":` + string(quoted) + `}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":2}}`)
	put(filepath.Join(receipt, "response"), response)
	put(filepath.Join(receipt, "events.jsonl"), stream)
	rc := semanticReceipt{Status: "validated", Model: "synthetic-model", Checksums: map[string]string{}}
	rc.Usage.Input, rc.Usage.Output = 10, 2
	for _, name := range []string{"request", "schema.json", "response", "events.jsonl"} {
		b, err := os.ReadFile(filepath.Join(receipt, name))
		if err != nil {
			t.Fatal(err)
		}
		rc.Checksums[name] = sumD(b)
	}
	b, _ = json.Marshal(rc)
	put(filepath.Join(receipt, "receipt.json"), b)
	run("assigned", "--replay", receipt)
	assigned := filepath.Join(root, "assigned")
	var result map[string]string
	b, err = os.ReadFile(filepath.Join(assigned, "ownership.json"))
	if err != nil || json.Unmarshal(b, &result) != nil || result["Q1"] != "T1" {
		t.Fatal("later task assignment missing", err)
	}
}
