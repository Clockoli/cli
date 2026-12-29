package attributionmapping

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributioncorpus"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

func TestClaudeExactNativeLineMappingAndReplay(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(dir, "claude.jsonl")
	first := `{"type":"user","timestamp":"2026-11-25T10:00:02Z","sessionId":"native-c","message":{"role":"user","content":"Fix synthetic task"}}` + "\n"
	second := `{"type":"assistant","timestamp":"2026-11-25T10:00:03Z","sessionId":"native-c","message":{"id":"msg-1","role":"assistant","usage":{"output_tokens":4}}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	if out, err := activitycollect.Collect(ctx, store, source); err != nil || out.Status != "complete" {
		t.Fatalf("collect: %+v %v", out, err)
	}
	if err := os.WriteFile(path, []byte(first+second), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if out, err := activitycollect.Collect(ctx, store, source); err != nil || out.Status != "complete" || (i == 1 && out.UsageEvents != 0) {
			t.Fatalf("append/replay: %+v %v", out, err)
		}
	}
	dbpath := filepath.Join(dir, "activity.sqlite")
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`create table activities(activity_alias text,event_alias text,agent text,logical_alias text,utc text,native_turn_alias text,source_id text)`); err != nil {
		t.Fatal(err)
	}
	idKey, aliasKey := []byte("identity"), []byte("alias")
	event := attributioncorpus.DigestAlias(aliasKey, "E", attributioncorpus.IdentityEvent(idKey, "claude", "C1", "line:1"))
	activity := nativeAlias(aliasKey, "A", "activity", event)
	if _, err = db.Exec(`insert into activities values(?,?,?,?,?,?,?)`, activity, event, "claude", "", "2026-11-25T10:00:02.000Z", "", "C1"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	hash := func(p string) string {
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:])
	}
	sid, err := store.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Store: store, ActivityDB: dbpath, ActivitySHA256: hash(dbpath), IdentityKey: idKey, AliasKey: aliasKey, Sources: map[string]Source{"C1": {Agent: "claude", SourcePath: path, NativeSessionID: "native-c", SHA256: hash(path)}}}
	mapped, err := Build(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	expected := store.ScopedID("observation", sid, "0", "message", "user")
	if len(mapped) != 1 || mapped[activity].EvidenceID != expected || mapped[activity].NativeTurnAlias != "" {
		t.Fatalf("not an exact native user observation: %+v", mapped)
	}
	cfg.Sources["C1"] = Source{Agent: "claude", SourcePath: path, SHA256: hash(path)}
	if m, e := Build(ctx, cfg); m != nil || !errors.Is(e, ErrUnsupported) {
		t.Fatalf("missing native ID accepted: %v", e)
	}
	cfg.Sources["C1"] = Source{Agent: "claude", SourcePath: path, NativeSessionID: "other", SHA256: hash(path)}
	if m, e := Build(ctx, cfg); m != nil || !errors.Is(e, ErrMismatch) {
		t.Fatalf("wrong native ID accepted: %v", e)
	}
	cfg.Sources["C1"] = Source{Agent: "claude", SourcePath: path, NativeSessionID: "native-c", SHA256: hash(path)}
	db, err = sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`insert into activities values(?,?,?,?,?,?,?)`, nativeAlias(aliasKey, "A", "activity", attributioncorpus.DigestAlias(aliasKey, "E", attributioncorpus.IdentityEvent(idKey, "claude", "C1", "line:2"))), attributioncorpus.DigestAlias(aliasKey, "E", attributioncorpus.IdentityEvent(idKey, "claude", "C1", "line:2")), "claude", "", "2026-11-25T10:00:02.000Z", "", "C1")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	cfg.ActivitySHA256 = hash(dbpath)
	if m, e := Build(ctx, cfg); m != nil || e == nil {
		t.Fatal("missing native user observation accepted")
	}
	if !strings.HasPrefix(event, "E") {
		t.Fatal("invalid fixture alias")
	}
}

func TestStrictClaudePhysicalReadRejectsMetadataOnlyMixedNativeIDs(t *testing.T) {
	cursor := activitystore.CursorState{Offset: 5, SourceSize: 5, SourceIdentity: "synthetic"}
	read := ai.LocalActivityRead{Cursor: ai.ClockoliJSONLCursor{Offset: 5, SourceID: "synthetic"}, MixedNativeIDs: true}
	if strictClaudePhysicalRead(read, cursor) {
		t.Fatal("mixed native IDs accepted when final cursor and projected records agree")
	}
	read.MixedNativeIDs = false
	if !strictClaudePhysicalRead(read, cursor) {
		t.Fatal("unmixed complete read rejected")
	}
}
