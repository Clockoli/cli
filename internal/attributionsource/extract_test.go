package attributionsource

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractUsesFrozenProjectionWithoutOutputDatabase(t *testing.T) {
	dir := t.TempDir()
	key := []byte(strings.Repeat("k", 32))
	keyPath := filepath.Join(dir, "key")
	if err := os.WriteFile(keyPath, key, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent.jsonl")
	lines := strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"native"}}`,
		`{"timestamp":"2026-12-01T10:01:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review release"}]}}`,
		`{"timestamp":"2026-12-01T10:02:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Continue"}]}}`,
		`{"timestamp":"2026-12-02T10:02:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Future request"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	inventory := map[string]Entry{"C1": {Agent: "codex", SourcePath: path, NativeSessionID: "native"}}
	got, err := Extract(context.Background(), ExtractConfig{Sources: inventory, IdentityKey: key, CohortStartUTC: "2026-12-01T00:00:00.000Z", CutoffUTC: "2026-12-02T00:00:00.000Z"})
	if err != nil || len(got.Sources) != 1 || len(got.Segments) != 2 || got.Segments[1].Request != "Continue" || got.Segments[1].NativeText != "Continue" || got.Segments[1].Offset <= got.Segments[0].Offset {
		t.Fatalf("extraction: %+v, %v", got.Result, err)
	}
	mapPath := filepath.Join(dir, "sources.json")
	raw, _ := json.Marshal(inventory)
	if err = os.WriteFile(mapPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "frozen.sqlite")
	_, err = Build(context.Background(), Config{SourceMap: mapPath, IdentityKey: keyPath, CohortStartUTC: "2026-12-01T00:00:00.000Z", CutoffUTC: "2026-12-02T00:00:00.000Z", Output: out, TitlesOutput: filepath.Join(dir, "titles.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", out)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT segment_id,source_id,utc,origin,request,inherited_copy FROM segments ORDER BY utc`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for i := 0; rows.Next(); i++ {
		if i >= len(got.Segments) {
			t.Fatal("more frozen segments")
		}
		var id, source, at, origin, request string
		var inherited int
		if err = rows.Scan(&id, &source, &at, &origin, &request, &inherited); err != nil {
			t.Fatal(err)
		}
		g := got.Segments[i]
		if g.ID != id || g.SourceID != source || g.Timestamp != at || g.Origin != origin || g.Request != request || g.Inherited != (inherited != 0) {
			t.Fatalf("projection changed: %+v", g)
		}
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
}
