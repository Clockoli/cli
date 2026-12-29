package clockoli

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionsource"
)

func TestExplicitRunSelectedOpenCodeProofRejectsWALTextChangeAtFinalGate(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "opencode.db")
	native, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	for _, query := range []string{
		`CREATE TABLE session(id TEXT); CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT); CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);`,
		`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0`,
		`INSERT INTO session VALUES('selected'); INSERT INTO message VALUES('u','selected',1796100000000,'{"role":"user"}'); INSERT INTO part VALUES('p','u','selected','{"type":"text","text":"Fix synthetic task"}',1796100000000)`,
	} {
		if _, err := native.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	first, err := attributionopencode.Read(ctx, path)
	if err != nil || !first.Sessions["selected"] {
		t.Fatalf("synthetic OpenCode source unavailable: %v", err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, err := store.SourceID("opencode", "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	p := &attributionRunPublication{store: store, sourceHashes: map[string]string{id: first.Fingerprint}}
	inventory := map[string]attributionsource.Entry{"selected": {Agent: "opencode", SourcePath: path, NativeSessionID: "selected"}}
	gate := attributionRunSourceGate(ctx, p, inventory, false, nil)
	mutated := false
	callback := func() error {
		if err := gate(); err != nil {
			return err
		}
		if !mutated {
			// The source changes after the first gate's read, while that
			// callback is still running. The second gate must reject it.
			if _, err := native.Exec(`UPDATE part SET data='{"type":"text","text":"Fix different task"}' WHERE id='p'`); err != nil {
				return err
			}
			mutated = true
		}
		return nil
	}
	if err := callback(); err != nil || !mutated {
		t.Fatalf("first prewrite callback failed: mutated=%t err=%v", mutated, err)
	}
	if err := callback(); err == nil || !strings.Contains(err.Error(), "source changed") {
		t.Fatalf("final prewrite check accepted changed WAL text: %v", err)
	}
}

func TestExplicitRunSelectedJSONLProofDoesNotCapCompleteSourceSize(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(root, "large.jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	const size = int64(65 << 20) // Above the automatic path's shared 64 MiB fallback budget.
	if err := file.Truncate(size); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	hash, err := runPreparationHash(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.SourceID("codex", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "codex", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Offset: size, SourceSize: size, Fingerprint: hash, SourceIdentity: store.ScopedID("synthetic-large-physical-source"), Status: "complete"}}, Outcome: activitystore.ScanOutcome{Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	p := &attributionRunPublication{store: store, sourceHashes: map[string]string{id: hash}}
	inventory := map[string]attributionsource.Entry{"large": {Agent: "codex", SourcePath: path}}
	if err := explicitRunSelectedJSONLProof(ctx, p, inventory); err != nil {
		t.Fatalf("complete large source rejected: %v", err)
	}
}

func TestExplicitRunSelectedJSONLProofChecksEverySelectedCursor(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	p := &attributionRunPublication{store: store, sourceHashes: map[string]string{}}
	inventory := map[string]attributionsource.Entry{}
	for _, agent := range []string{"codex", "claude"} {
		path := filepath.Join(root, agent+".jsonl")
		body := []byte(`{"synthetic":"one"}` + "\n")
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		hash, err := runPreparationHash(path)
		if err != nil {
			t.Fatal(err)
		}
		id, err := store.SourceID(agent, "jsonl", path)
		if err != nil {
			t.Fatal(err)
		}
		p.sourceHashes[id] = hash
		inventory[agent] = attributionsource.Entry{Agent: agent, SourcePath: path}
		if err := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: agent, Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Offset: int64(len(body)), SourceSize: int64(len(body)), Fingerprint: hash, SourceIdentity: store.ScopedID("synthetic-physical-source", agent), Status: "complete"}}, Outcome: activitystore.ScanOutcome{Status: "complete"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := explicitRunSelectedJSONLProof(ctx, p, inventory); err != nil {
		t.Fatalf("unchanged complete sources rejected: %v", err)
	}
	claude := inventory["claude"].SourcePath
	if err := os.WriteFile(claude, []byte(`{"synthetic":"two"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := explicitRunSelectedJSONLProof(ctx, p, inventory); err == nil || !strings.Contains(err.Error(), "source changed") {
		t.Fatalf("same-size rewrite of second selected source accepted: %v", err)
	}
	if err := os.WriteFile(claude, []byte(`{"synthetic":"one"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, []byte(`{"synthetic":"one"}`+"\n"+`{"extra":true}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := explicitRunSelectedJSONLProof(ctx, p, inventory); err == nil {
		t.Fatal("append beyond complete cursor accepted")
	}
}
