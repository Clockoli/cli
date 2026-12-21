package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestStrategyDPrivateRetrospective(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(root, "snapshot")
	bridge := filepath.Join(in, "bridge")
	nonce := strings.Repeat("a", 32)
	dir := filepath.Join(bridge, nonce)
	export := timeExport(t)
	files := map[string]string{}
	put := func(path string, raw []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".clockoli/tasks.json", "times/2026-08/tester.jsonl"} {
		raw, e := os.ReadFile(filepath.Join(export, name))
		if e != nil {
			t.Fatal(e)
		}
		put(filepath.Join(dir, name), raw)
		files[name] = sumD(raw)
	}
	manifest, _ := json.Marshal(map[string]any{"version": 1, "nonce": nonce, "repository": map[string]any{"id": 42, "branch": "clockoli/users/7", "headSha": strings.Repeat("a", 40), "storageLogin": "tester"}, "actors": []any{map[string]any{"kind": "human", "id": "github:123", "name": "tester"}}, "files": files})
	manifest = append(manifest, '\n')
	put(filepath.Join(bridge, nonce+".manifest.json"), manifest)
	marker, _ := json.Marshal(map[string]any{"version": 1, "nonce": nonce, "manifestSha256": sumD(manifest)})
	put(filepath.Join(bridge, nonce+".complete.json"), append(marker, '\n'))
	run := func(target string, extra ...string) int {
		var log bytes.Buffer
		code := Run(append([]string{"attribution", "replay", "--from", "2026-08-26", "--to", "2026-08-27", "--snapshot", in, "--out", filepath.Join(root, target)}, extra...), &log, &log)
		t.Log(log.String())
		return code
	}
	if run("missing") != 0 {
		t.Fatal("missing sources")
	}
	journal := filepath.Join(in, "claude", "projects", "test", "session.jsonl")
	put(journal, []byte(`{"type":"user","sessionId":"abc","timestamp":"2026-08-24T12:00:00Z","message":{"role":"user","content":"Plan the drift investigation"}}`+"\n"+`{"type":"user","sessionId":"abc","timestamp":"2026-08-26T12:00:00Z","message":{"role":"user","content":[{"type":"text","text":"Investigate"},{"type":"text","text":"drift"}]}}`+"\n"))
	seal, e := snapshotDigest(in)
	if e != nil {
		t.Fatal(e)
	}
	if run("prepare") != 0 {
		t.Fatal("prepare")
	}
	receipt := filepath.Join(root, "prepare", "0")
	request, e := os.ReadFile(filepath.Join(receipt, "request"))
	if e != nil || !bytes.Contains(request, []byte("drift")) || !bytes.Contains(request, []byte("Plan the drift investigation")) || bytes.Contains(request, []byte("PRIVATE-CANARY")) {
		t.Fatal("invalid corpus", e)
	}
	raw := []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[]}]}`)
	msg, _ := json.Marshal(string(raw))
	events := []byte(`{"type":"thread.started"}
{"type":"turn.started"}
{"type":"item.completed","item":{"type":"agent_message","text":` + string(msg) + `}}
{"type":"turn.completed","usage":{"input_tokens":99,"output_tokens":4}}`)
	put(filepath.Join(receipt, "response"), raw)
	put(filepath.Join(receipt, "events.jsonl"), events)
	rc := semanticReceipt{Status: "validated", Model: "offline", Checksums: map[string]string{}}
	rc.Usage.Input = 99
	rc.Usage.Output = 4
	for _, name := range []string{"request", "schema.json", "response", "events.jsonl"} {
		b, err := os.ReadFile(filepath.Join(receipt, name))
		if err != nil {
			t.Fatal(err)
		}
		rc.Checksums[name] = sumD(b)
	}
	b, _ := json.Marshal(rc)
	put(filepath.Join(receipt, "receipt.json"), b)
	if run("first", "--replay", receipt) != 0 || run("second", "--replay", receipt) != 0 {
		t.Fatal("offline replay")
	}
	read := func(target string) []byte {
		b, e := os.ReadFile(filepath.Join(root, target, "calendar.json"))
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	first := read("first")
	if !bytes.Equal(first, read("second")) || run("first", "--replay", receipt) == 0 {
		t.Fatal("unstable replay")
	}
	put(filepath.Join(receipt, "response"), []byte("{}"))
	if run("invalid", "--replay", receipt) == 0 || !bytes.Equal(first, read("first")) {
		t.Fatal("accepted damaged receipt")
	}
	if _, e = os.Stat(filepath.Join(root, "invalid", "calendar.json")); !os.IsNotExist(e) {
		t.Fatal("published invalid result")
	}
	// A later invalid packet must leave the first invocation receipt available
	// without publishing a partial set of semantic decisions or resources.
	var longJournal strings.Builder
	for i := 0; i < 120; i++ {
		row, _ := json.Marshal(map[string]any{"type": "user", "sessionId": fmt.Sprintf("many-%d", i/60), "timestamp": "2026-08-26T12:00:00Z", "message": map[string]any{"role": "user", "content": fmt.Sprintf("Investigate build step %d: %s", i, strings.Repeat("inspect operation state and update tests. ", 300))}})
		longJournal.Write(row)
		longJournal.WriteByte('\n')
	}
	put(journal, []byte(longJournal.String()))
	if run("multi-prep") != 0 {
		t.Fatal("multi packet preparation")
	}
	multi := filepath.Join(root, "multi-prep")
	packets, err := filepath.Glob(filepath.Join(multi, "*", "request"))
	if err != nil || len(packets) < 2 {
		t.Fatal("fixture did not create multiple packets", err, len(packets))
	}
	for i, path := range packets {
		dir := filepath.Dir(path)
		answer := raw
		if i == 1 {
			answer = []byte(`{}`)
		}
		quoted, _ := json.Marshal(string(answer))
		stream := []byte(`{"type":"thread.started"}` + "\n" + `{"type":"turn.started"}` + "\n" + `{"type":"item.completed","item":{"type":"agent_message","text":` + string(quoted) + `}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":99,"output_tokens":4}}`)
		put(filepath.Join(dir, "response"), answer)
		put(filepath.Join(dir, "events.jsonl"), stream)
		receipt := semanticReceipt{Status: "validated", Model: "offline", Checksums: map[string]string{}}
		receipt.Usage.Input, receipt.Usage.Output = 99, 4
		for _, name := range []string{"request", "schema.json", "response", "events.jsonl"} {
			content, e := os.ReadFile(filepath.Join(dir, name))
			if e != nil {
				t.Fatal(e)
			}
			receipt.Checksums[name] = sumD(content)
		}
		encoded, _ := json.Marshal(receipt)
		put(filepath.Join(dir, "receipt.json"), encoded)
	}
	if run("partial", "--replay", multi) == 0 {
		t.Fatal("accepted invalid second packet")
	}
	if _, e = os.Stat(filepath.Join(root, "partial", "calendar.json")); !os.IsNotExist(e) {
		t.Fatal("published a partial calendar")
	}
	partialDB, e := sql.Open("sqlite", "file:"+filepath.Join(root, "partial", "activity.sqlite")+"?mode=ro")
	if e != nil {
		t.Fatal(e)
	}
	defer partialDB.Close()
	var invocations, publications int
	if e = partialDB.QueryRow(`SELECT count(*) FROM attribution_usage`).Scan(&invocations); e != nil || invocations != 2 {
		t.Fatal("valid transport receipts lost", invocations, e)
	}
	if e = partialDB.QueryRow(`SELECT count(*) FROM reconciliation_publications`).Scan(&publications); e != nil || publications != 0 {
		t.Fatal("partial decisions published", publications, e)
	}
	put(journal, []byte("changed"))
	r := retrospective{in: in}
	if r.verify(t.Context(), seal) == nil {
		t.Fatal("accepted changed source")
	}
}

func TestStrategyDGenericAndOpenCode(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, err)
	home := filepath.Join(root, "snapshot")
	gcheck(t, os.MkdirAll(home, 0700))
	grants := gInputs(t, home)
	p := AttributionRunPreparation{Destination: "test", StorageLogin: "sample", ActorKind: "human", ActorID: "actor"}
	grant := genericAuthorization{Destination: p.Destination, Login: p.StorageLogin, ActorKind: p.ActorKind, ActorID: p.ActorID, Provider: "codex", Sources: grants[:2]}
	gfile(t, filepath.Join(home, "generic-grants.json"), gjson(grant))
	base := filepath.Join(home, "opencode")
	gcheck(t, os.Mkdir(base, 0700))
	db, err := sql.Open("sqlite", filepath.Join(base, "opencode.db"))
	gcheck(t, err)
	_, err = db.Exec(`CREATE TABLE session(id TEXT); CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT); CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);
 INSERT INTO session VALUES('sample');INSERT INTO message VALUES('one','sample',?1,'{"role":"user"}');
 INSERT INTO part VALUES('part','one','sample','{"type":"text","text":"Design a lake survey"}',?1);
 INSERT INTO message VALUES('earlier','sample',?2,'{"role":"user"}');
 INSERT INTO part VALUES('earlier-part','earlier','sample','{"type":"text","text":"Plan the lake survey"}',?2)`, gtime().Add(-time.Hour).UnixMilli(), gtime().AddDate(0, 0, -7).UnixMilli())
	gcheck(t, err)
	gcheck(t, db.Close())
	ctx := t.Context()
	s, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "ledger", "activity.sqlite")))
	gcheck(t, err)
	defer s.Close()
	r := retrospective{store: s, in: home, lo: gtime().AddDate(0, 0, -3), contextLo: time.Unix(0, 0).UTC(), start: gtime().AddDate(0, 0, -1), end: gtime()}
	gcheck(t, r.discover(ctx, p))
	counts := map[string]int{}
	for _, ev := range r.events {
		counts[ev.Agent]++
	}
	if counts["opencode"] != 2 || counts["kimi"] == 0 || counts["kilocode"] == 0 {
		t.Fatal(counts)
	}
	var older bool
	for _, ev := range r.events {
		older = older || ev.Agent == "opencode" && ev.At < r.start.UnixMilli() && ev.Text == "Plan the lake survey"
	}
	if !older {
		t.Fatal("OpenCode conversation ancestry was limited by the reporting window")
	}
	gcheck(t, r.generic.verify(ctx))
	p.ActorID = "other"
	if err = r.discover(ctx, p); err == nil {
		t.Fatal("grant reused across scopes")
	}
}
