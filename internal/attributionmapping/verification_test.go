package attributionmapping

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

func TestJSONLMappingProofFallbackBoundsAndMutation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: filepath.Join(dir, "private")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(dir, "source.jsonl")
	data := []byte("{\"type\":\"session_meta\",\"payload\":{\"id\":\"synthetic\"}}\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	read, err := ai.ReadClockoliJSONLSource(ctx, path, ai.ClockoliJSONLCursor{}, func(int64, bool, []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	cursor := activitystore.CursorState{Generation: 1, Status: "complete", Offset: int64(len(data)), SourceSize: int64(len(data)), Fingerprint: hex.EncodeToString(sum[:]), SourceIdentity: read.Cursor.SourceID}
	id, err := store.SourceID("codex", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "codex", Type: "jsonl", CursorState: cursor}, Outcome: activitystore.ScanOutcome{Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	src := Source{Agent: "codex", SourcePath: path, SHA256: cursor.Fingerprint}
	budget := int64(3 * len(data))
	if err := verifyMappingJSONL(ctx, store, src, cursor, &budget); err != nil || budget != 0 {
		t.Fatalf("exact fallback: %v budget=%d", err, budget)
	}
	budget = int64(3*len(data) - 1)
	if err := verifyMappingJSONL(ctx, store, src, cursor, &budget); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("fallback over budget: %v", err)
	}
	if _, ok := activitycollect.PhysicalFileVersion(path); ok {
		// Obtain the real collector marker; do not forge a physical proof.
		out, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path})
		if err != nil || out.Status != "complete" {
			t.Fatalf("collector proof unavailable: %v %+v", err, out)
		}
		current, found, err := store.Cursor(ctx, id)
		if err != nil || !found || current != cursor {
			t.Fatalf("collector cursor changed: %v", err)
		}
		budget := int64(0)
		if err := verifyMappingJSONL(ctx, store, src, cursor, &budget); err != nil || budget != 0 {
			t.Fatalf("physical proof unexpectedly needs a file budget: %v", err)
		}
	}
	changed := append([]byte(nil), data...)
	changed[12] = 'X'
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	budget = int64(3 * len(data))
	if err := verifyMappingJSONL(ctx, store, src, cursor, &budget); !errors.Is(err, ErrMismatch) {
		t.Fatalf("same-size rewrite: %v", err)
	}
	if err := os.WriteFile(path, append(data, 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	budget = int64(3 * len(data))
	if err := verifyMappingJSONL(ctx, store, src, cursor, &budget); err == nil {
		t.Fatal("append accepted")
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	src.SHA256 = strings.Repeat("0", 64)
	budget = int64(3 * len(data))
	if err := verifyMappingJSONL(ctx, store, src, cursor, &budget); err == nil {
		t.Fatal("wrong expected fingerprint accepted")
	}
	src.SHA256 = cursor.Fingerprint
	wrongIdentity := cursor
	wrongIdentity.SourceIdentity = strings.Repeat("f", 64)
	budget = int64(3 * len(data))
	if err := verifyMappingJSONL(ctx, store, src, wrongIdentity, &budget); !errors.Is(err, ErrMismatch) {
		t.Fatalf("wrong physical source accepted: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	budget = int64(3 * len(data))
	if err := verifyMappingJSONL(cancelled, store, src, cursor, &budget); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("cancelled verification accepted: %v", err)
	}
}

func TestClaudeCandidateRejectsMixedMetadataIdentity(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: filepath.Join(dir, "private")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(dir, "claude.jsonl")
	for name, line := range map[string]string{
		"different": `{"type":"user","sessionId":"native-a"}` + "\n" + `{"type":"metadata","sessionId":"native-b"}` + "\n" + `{"type":"user","sessionId":"native-a"}` + "\n",
		"null":      `{"type":"metadata","sessionId":null}` + "\n",
		"duplicate": `{"sessionId":"native-a","sessionId":"native-a"}` + "\n",
		"alias":     `{"sessionId":"native-a","SESSIONID":"native-a"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(line), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := claudeCandidates(ctx, Source{Agent: "claude", SourcePath: path, NativeSessionID: "native-a"}, []byte("id"), []byte("alias"), "C1", "source", store)
			if !errors.Is(err, ErrMismatch) {
				t.Fatalf("invalid native identity accepted: %v", err)
			}
		})
	}
}

func TestClaudeCandidateAllowsOmittedMetadataIdentityAfterExplicitOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claude.jsonl")
	data := `{"type":"metadata","sessionId":"native-a"}` + "\n" + `{"type":"metadata","other":"synthetic"}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := claudeCandidates(context.Background(), Source{Agent: "claude", SourcePath: path, NativeSessionID: "native-a"}, []byte("id"), []byte("alias"), "C1", "source", nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("omitted metadata after proven native owner rejected: count=%d err=%v", len(got), err)
	}
}

func TestClaudeCandidateMapsInheritedNativeUser(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	private := filepath.Join(root, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(root, "claude.jsonl")
	data := `{"type":"metadata","sessionId":"native-a"}` + "\n" + `{"type":"user","timestamp":"2026-11-25T10:00:02Z","message":{"role":"user","content":"Synthetic user request"}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := claudeCandidates(ctx, Source{Agent: "claude", SourcePath: path, NativeSessionID: "native-a"}, []byte("id"), []byte("alias"), "C1", "source", store)
	if err != nil || len(got) != 1 {
		t.Fatalf("collector-backed inherited user omitted: count=%d err=%v", len(got), err)
	}
}

func TestNativeCandidateInvocationBounds(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: filepath.Join(dir, "private")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(dir, "source.jsonl")
	for _, tc := range []struct{ name, agent, data string }{
		{"claude_oversized", "claude", `{"type":"metadata","sessionId":"a","padding":"` + strings.Repeat("x", 17<<20) + `"}` + "\n"},
		{"codex_oversized_user", "codex", `{"type":"session_meta","payload":{"id":"a"}}` + "\n" + `{"type":"response_item","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"message","role":"user","content":"` + strings.Repeat("x", 11<<20) + `"}}` + "\n"},
		{"claude_many", "claude", `{"type":"user","sessionId":"a","timestamp":"2026-11-25T10:00:02Z","message":{"role":"user","content":"x"}}` + "\n"},
		{"codex_many", "codex", `{"type":"session_meta","payload":{"id":"a"}}` + "\n" + `{"type":"response_item","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"message","role":"user"}}` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := tc.data
			if strings.HasSuffix(tc.name, "many") {
				data = strings.Repeat(data, 10002)
			}
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			src := Source{Agent: tc.agent, SourcePath: path, NativeSessionID: "a"}
			var got map[string]nativeCandidate
			if tc.agent == "claude" {
				got, err = claudeCandidates(ctx, src, []byte("id"), []byte("alias"), "C1", "source", store)
			} else {
				got, err = codexCandidates(ctx, src, []byte("id"), []byte("alias"), "C1", "source", store)
			}
			if !errors.Is(err, ErrUnsupported) || got != nil {
				t.Fatalf("unbounded candidate admitted: count=%d err=%v", len(got), err)
			}
		})
	}
}

func TestCodexCandidateLargeCompactionContinues(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "codex.jsonl")
	data := `{"type":"session_meta","payload":{"id":"a"}}` + "\n" +
		`{"type":"compacted","payload":{"replacement_history":[{"role":"user","content":"` + strings.Repeat("x", 30<<20) + `"}]}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"message","role":"user"}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: storeDir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got, err := codexCandidates(ctx, Source{Agent: "codex", SourcePath: path}, []byte("id"), []byte("alias"), "C1", "source", store)
	if err != nil || len(got) != 1 {
		t.Fatalf("large compaction suppressed following direct user: count=%d err=%v", len(got), err)
	}
	invalid := strings.Replace(data, strings.Repeat("x", 30<<20), strings.Repeat("x", (30<<20)-1)+"\x01", 1)
	if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := codexCandidates(ctx, Source{Agent: "codex", SourcePath: path}, []byte("id"), []byte("alias"), "C1", "source", store); got != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("invalid oversized compaction accepted: %v", err)
	}
}

func TestNativeCandidateSharedInvocationBudget(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "source.jsonl")
	data := `{"type":"metadata","sessionId":"a"}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	limits := &candidateLimits{bytes: int64(len(data)), count: maxNativeCandidates}
	ctx = context.WithValue(ctx, candidateLimitsKey{}, limits)
	src := Source{Agent: "claude", SourcePath: path, NativeSessionID: "a"}
	if got, err := claudeCandidates(ctx, src, nil, nil, "C1", "source", nil); err != nil || len(got) != 0 || limits.bytes != 0 {
		t.Fatalf("first candidate pass: %v count=%d remaining=%d", err, len(got), limits.bytes)
	}
	if got, err := claudeCandidates(ctx, src, nil, nil, "C1", "source", nil); !errors.Is(err, ErrUnsupported) || got != nil {
		t.Fatalf("shared byte allowance bypassed: %v", err)
	}
}

func TestBuildBoundsActivityResultInventory(t *testing.T) {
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
	path := filepath.Join(dir, "activity.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`create table activities(activity_alias text,event_alias text,agent text,logical_alias text,utc text,native_turn_alias text,source_id text)`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`insert into activities values(?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxNativeCandidates+1; i++ {
		event := "E" + strconv.Itoa(i)
		if _, err := stmt.Exec(nativeAlias([]byte("alias"), "A", "activity", event), event, "codex", "", "2026-11-25T10:00:02.000Z", "", "C1"); err != nil {
			t.Fatal(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bytes)
	got, err := Build(ctx, Config{Store: store, ActivityDB: path, ActivitySHA256: hex.EncodeToString(sum[:]), IdentityKey: []byte("id"), AliasKey: []byte("alias"), Sources: map[string]Source{"C1": {Agent: "codex", SourcePath: path}}})
	if got != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("oversized activity inventory admitted: %v", err)
	}
}
