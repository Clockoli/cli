package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

func mapCursorFixture(t *testing.T) (string, string, map[string]bool) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	path := filepath.Join(root, "claude", "projects", "project", "large.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < 10001; i++ {
		fmt.Fprintf(&b, `{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native","message":{"role":"user","content":"synthetic-%05d"}}`+"\n", i)
	}
	if b.Len() <= 1<<20 {
		t.Fatal("fixture is not large")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "matching-progress"), path, map[string]bool{"claude\x00" + path: true}
}

func mapCursorSelect(root string, allowed map[string]bool) (map[string]attributionsource.Entry, int, error) {
	return automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"claude": true}, 1, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, root)
}

func TestAutomaticSingleCodexRotationDoesNotPinOnDeferredSource(t *testing.T) {
	root := filepath.Join(t.TempDir(), "matching-progress")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	sources := []ai.LocalActivitySource{
		{Harness: "codex", Path: filepath.Join(root, "recent")},
		{Harness: "codex", Path: filepath.Join(root, "unsupported")},
		{Harness: "codex", Path: filepath.Join(root, "aged")},
	}
	for i, source := range sources {
		at := time.Now().Add(-time.Duration(i+1) * 24 * time.Hour)
		if err := os.WriteFile(source.Path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(source.Path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int{0, 1, 2, 0} {
		chosen, err := automaticMapSingleCodexRotation(root, sources)
		if err != nil || len(chosen) != len(sources) || chosen[0].Path != sources[want].Path {
			t.Fatalf("rotation selected index=%d expected=%d err=%v", indexSourcePath(sources, chosen), want, err)
		}
	}
}

func TestAutomaticSingleCodexRotationAgedSurvivesNewArrivals(t *testing.T) {
	root := filepath.Join(t.TempDir(), "matching-progress")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	aged := ai.LocalActivitySource{Harness: "codex", Path: filepath.Join(root, "aged")}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.WriteFile(aged.Path, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(aged.Path, old, old); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		recent := ai.LocalActivitySource{Harness: "codex", Path: filepath.Join(root, fmt.Sprintf("new-%d", i))}
		if err := os.WriteFile(recent.Path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		ordered := []ai.LocalActivitySource{recent, aged}
		got, err := automaticMapSingleCodexRotation(root, ordered)
		if err != nil {
			t.Fatal(err)
		}
		want := recent.Path
		if i%2 == 1 {
			want = aged.Path
		}
		if got[0].Path != want {
			t.Fatalf("aged source starved at arrival %d", i)
		}
	}
}

func indexSourcePath(sources, chosen []ai.LocalActivitySource) int {
	if len(chosen) != 0 {
		for i, source := range sources {
			if source.Path == chosen[0].Path {
				return i
			}
		}
	}
	return -1
}

func TestAutomaticMapCursorDefersMultiSessionClaudeWithoutLosingCodex(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codex := filepath.Join(root, "codex", "sessions", "2026", "12", "01", "rollout.jsonl")
	claude := filepath.Join(root, "claude", "projects", "project", "session.jsonl")
	for _, p := range []string{codex, claude} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(codex, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"native-codex"}}`+"\n"+`{"type":"event_msg","timestamp":"2026-12-01T10:00:01Z","payload":{"type":"user_message","message":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	first := `{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native-a","message":{"role":"user","content":"synthetic"}}` + "\n"
	second := `{"type":"user","timestamp":"2026-12-01T10:00:01Z","sessionId":"native-b","message":{"role":"user","content":"synthetic"}}` + "\n"
	usage := `{"type":"assistant","timestamp":"2026-12-01T10:00:02Z","sessionId":"native-b","message":{"id":"synthetic-msg","role":"assistant","usage":{"input_tokens":10,"output_tokens":5}}}` + "\n"
	original := first + second + usage
	if err := os.WriteFile(claude, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	progress := filepath.Join(root, "progress")
	allowed := map[string]bool{"codex\x00" + codex: true, "claude\x00" + claude: true}
	selected := map[string]bool{"codex": true, "claude": true}
	selectMap := func() {
		t.Helper()
		got, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, progress)
		if err != nil || len(got) != 1 || deferred != 1 {
			t.Fatalf("Codex must survive while Claude remains retryable: entries=%d deferred=%d err=%v", len(got), deferred, err)
		}
		entry, ok := got[automaticSourceAlias("codex", codex)]
		if !ok || entry.Agent != "codex" || entry.NativeSessionID != "native-codex" || entry.SourcePath != codex {
			t.Fatalf("wrong surviving source map: %+v", got)
		}
	}
	baseline, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, nil, progress)
	if err != nil || len(baseline) != 2 || deferred != 0 || baseline[automaticSourceAlias("claude", claude)].NativeSessionID != "native-a" {
		t.Fatalf("single-session baseline must be complete: %d %d %v", len(baseline), deferred, err)
	}
	f, err := os.OpenFile(claude, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(second + usage)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal("synthetic append failed")
	}
	selectMap()
	if raw, err := os.ReadFile(claude); err != nil || string(raw) != original {
		t.Fatal("deferred source observations and usage must not be altered")
	}
	info, err := os.Stat(claude)
	if err != nil {
		t.Fatal(err)
	}
	remaining := int64(32 << 20)
	_, _, err = automaticMapReadIncrement(context.Background(), progress, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: claude}, info, &remaining)
	if !errors.Is(err, errAutomaticUnsupportedNativeLayout) {
		t.Fatalf("distinct native IDs need typed unsupported-layout error: %v", err)
	}
	var checkpoint automaticMapCheckpoint
	if err := automaticMapLoad(automaticMapStatePath(progress, "claude\x00"+claude), &checkpoint); err != nil || checkpoint.Cursor.Offset >= info.Size() {
		t.Fatalf("unsupported Claude source cannot have completed map cursor: %+v %v", checkpoint, err)
	}
	selectMap() // Retry must not claim complete or suppress the Codex source.
	if err := os.WriteFile(claude, []byte(first+second+first), 0600); err != nil {
		t.Fatal(err)
	}
	selectMap() // A changed source remains deferred, not an old single-ID map.
	if strict, _, err := automaticSelectedSourceMapProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, nil); err == nil || strict != nil {
		t.Fatal("advanced non-cursor map must fail closed on multi-session physical Claude file")
	}
	if err := os.WriteFile(claude, []byte(first+`{"type":"user","timestamp":"2026-12-01T10:00:01Z","sessionId":`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, _, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, nil, progress); err == nil || got != nil {
		t.Fatalf("malformed native identity must remain a hard error, not deferred: %v", err)
	}
	if err := os.WriteFile(claude, []byte(first+`{"type":"user","timestamp":"2026-12-01T10:00:01Z","sessionId":"bad\u0000id","message":{"role":"user"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, _, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, nil, progress); err == nil || got != nil {
		t.Fatalf("invalid nonempty identity must be a hard error, not unsupported layout: %v", err)
	}
	if err := os.WriteFile(claude, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	recovered, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, nil, progress)
	if err != nil || len(recovered) != 2 || deferred != 0 || recovered[automaticSourceAlias("claude", claude)].NativeSessionID != "native-a" {
		t.Fatalf("replaced single-session source must recover without stale identity: %d %d %v", len(recovered), deferred, err)
	}
}

func TestAutomaticMapCursorLargeResumeAndRestart(t *testing.T) {
	root, path, allowed := mapCursorFixture(t)
	first, deferred, err := mapCursorSelect(root, allowed)
	if err != nil || len(first) != 0 || deferred != 1 {
		t.Fatalf("first %d %d %v", len(first), deferred, err)
	}
	state := automaticMapStatePath(root, "claude\x00"+path)
	var saved automaticMapCheckpoint
	if err := automaticMapLoad(state, &saved); err != nil || saved.Cursor.Offset <= 1<<20 || saved.Native != "native" {
		t.Fatalf("unpersisted cursor %+v %v", saved, err)
	}
	if saved.Verification.Offset != saved.Cursor.Offset || saved.Verification.MAC == "" {
		t.Fatal("Claude cursor and authenticated proof were not committed together")
	}
	bytes := mustReadMap(t, state)
	for _, forbidden := range []string{path, "synthetic-00000", "sessionId"} {
		if strings.Contains(string(bytes), forbidden) {
			t.Fatal("checkpoint contains raw source information")
		}
	}
	// Resume a cursor larger than the artificial allowance by persisting
	// authenticated prefix chunks; restart from disk on every invocation.
	saved.Verification = ai.ClockoliJSONLVerification{}
	if err := automaticMapSave(root, state, saved); err != nil {
		t.Fatal(err)
	}
	var second map[string]attributionsource.Entry
	for i := 0; i < 20; i++ {
		second, deferred, err = automaticSelectedSourceMapCursorProgress(context.Background(), "", 256<<10, map[string]bool{"claude": true}, 1, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, root)
		if err != nil || len(second) != 0 {
			break
		}
		var next automaticMapCheckpoint
		if err := automaticMapLoad(state, &next); err != nil || next.Verification.Offset <= saved.Verification.Offset || next.Cursor != saved.Cursor || next.Native != saved.Native {
			t.Fatalf("Claude bounded proof did not progress: %+v %v", next, err)
		}
		saved = next
	}
	if err != nil || len(second) != 1 || deferred != 0 {
		t.Fatalf("second %d %d %v", len(second), deferred, err)
	}
	for _, e := range second {
		if e.NativeSessionID != "native" || e.SourcePath != path {
			t.Fatalf("bad entry %+v", e)
		}
	}
	again, _, err := mapCursorSelect(root, allowed)
	if err != nil || len(again) != 1 {
		t.Fatalf("restart %d %v", len(again), err)
	}
}

func TestAutomaticMapCursorFreshSourceLargerThanWorkAllowanceProgresses(t *testing.T) {
	root, path, allowed := mapCursorFixture(t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	const allowance = int64(512 << 10)
	if info.Size() <= allowance {
		t.Fatal("fixture must exceed a whole invocation allowance")
	}
	var mapped map[string]attributionsource.Entry
	var previous int64
	for attempt := 0; attempt < 40; attempt++ {
		mapped, _, err = automaticSelectedSourceMapCursorProgress(context.Background(), "", allowance, map[string]bool{"claude": true}, 1, allowed, 0, nil, root)
		if err != nil {
			t.Fatal(err)
		}
		if len(mapped) != 0 {
			break
		}
		var saved automaticMapCheckpoint
		if err := automaticMapLoad(automaticMapStatePath(root, "claude\x00"+path), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Cursor.Offset <= previous {
			t.Fatal("fresh source made no bounded progress")
		}
		previous = saved.Cursor.Offset
	}
	if len(mapped) != 1 {
		t.Fatal("fresh source remained deferred despite repeated allowances")
	}
}

func TestAutomaticMapCursorAppendPreservesVerifiedPrefixProgress(t *testing.T) {
	root, path, allowed := mapCursorFixture(t)
	// Establish a complete, previously verified source map first.
	for attempt := 0; attempt < 3; attempt++ {
		mapped, _, err := mapCursorSelect(root, allowed)
		if err != nil {
			t.Fatal(err)
		}
		if len(mapped) == 1 {
			break
		}
	}
	state := automaticMapStatePath(root, "claude\x00"+path)
	var before automaticMapCheckpoint
	if err := automaticMapLoad(state, &before); err != nil || before.Native != "native" || before.Verification.Offset != before.Cursor.Offset {
		t.Fatal("missing committed verified prefix")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(`{"type":"user","timestamp":"2026-12-01T11:00:00Z","sessionId":"native","message":{"role":"user","content":"new"}}` + "\n")
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal("append fixture failed")
	}
	const allowance = int64(256 << 10)
	_, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", allowance, map[string]bool{"claude": true}, 1, allowed, 0, nil, root)
	if err != nil || deferred != 1 {
		t.Fatal("changed prefix must remain deferred until proven")
	}
	var after automaticMapCheckpoint
	if err := automaticMapLoad(state, &after); err != nil || after.Cursor != before.Cursor || after.Native != before.Native || after.Verification.Offset <= 0 || after.Verification.Offset >= before.Cursor.Offset {
		t.Fatal("append discarded previous cursor instead of starting bounded verification")
	}
	var mapped map[string]attributionsource.Entry
	for attempt := 0; attempt < 40; attempt++ {
		mapped, _, err = automaticSelectedSourceMapCursorProgress(context.Background(), "", allowance, map[string]bool{"claude": true}, 1, allowed, 0, nil, root)
		if err != nil || len(mapped) != 0 {
			break
		}
	}
	if err != nil || len(mapped) != 1 {
		t.Fatal("append did not resume after bounded prefix verification")
	}
}

func TestAutomaticMapCursorRewriteReplaceAppendAndLoss(t *testing.T) {
	root, path, allowed := mapCursorFixture(t)
	if _, _, err := mapCursorSelect(root, allowed); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native","message":{"role":"user","content":"appended"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	var got map[string]attributionsource.Entry
	for i := 0; i < 3; i++ {
		got, _, err = mapCursorSelect(root, allowed)
		if err != nil || len(got) != 0 {
			break
		}
	}
	if err != nil || len(got) != 1 {
		t.Fatalf("append %d %v", len(got), err)
	}
	// In-place rewrite of a committed prefix must never inherit stale native.
	f, err = os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("other!"), int64(strings.Index(string(mustReadMap(t, path)), "native"))); err != nil {
		t.Fatal(err)
	}
	f.Close()
	got, deferred, err := mapCursorSelect(root, allowed)
	if err != nil || len(got) != 0 || deferred != 1 {
		t.Fatalf("mixed native after rewrite must stay deferred: %d %d %v", len(got), deferred, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"replacement","message":{"role":"user"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, _, err = mapCursorSelect(root, allowed)
	if err != nil || len(got) != 1 {
		t.Fatalf("replace %d %v", len(got), err)
	}
	for _, e := range got {
		if e.NativeSessionID != "replacement" {
			t.Fatalf("stale replacement %+v", e)
		}
	}
	if err := os.Remove(automaticMapStatePath(root, "claude\x00"+path)); err != nil {
		t.Fatal(err)
	}
	got, _, err = mapCursorSelect(root, allowed)
	if err != nil || len(got) != 1 {
		t.Fatalf("lost state restart %d %v", len(got), err)
	}
}

func TestAutomaticMapCursorMetadataOnlyBoundedEOFAndImplicitAppend(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	path := filepath.Join(root, "claude", "projects", "project", "metadata.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const lineage = "metadata-lineage"
	var b strings.Builder
	b.WriteString(`{"type":"progress","sessionId":"` + lineage + `"}` + "\n")
	for i := 0; i < 14000; i++ {
		fmt.Fprintf(&b, `{"type":"progress","metadata":"synthetic-%05d-padding-padding-padding-padding-padding-padding-padding"}`+"\n", i)
	}
	if b.Len() <= 512<<10 {
		t.Fatal("metadata fixture is below work allowance")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	progressRoot := filepath.Join(root, "progress")
	state := automaticMapStatePath(progressRoot, "claude\x00"+path)
	allowed := map[string]bool{"claude\x00" + path: true}
	const allowance = int64(512 << 10)
	var previous int64
	var complete automaticMapCheckpoint
	for attempt := 0; attempt < 80; attempt++ {
		mapped, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", allowance, map[string]bool{"claude": true}, 1, allowed, 0, nil, progressRoot)
		if err != nil || len(mapped) != 0 || deferred != 1 {
			t.Fatalf("metadata round %d: mapped=%d deferred=%d err=%v", attempt, len(mapped), deferred, err)
		}
		if err := automaticMapLoad(state, &complete); err != nil {
			t.Fatal(err)
		}
		if complete.Native != "" || !complete.SeedKnown || complete.SessionSeed != lineage || complete.Cursor.Offset <= previous {
			t.Fatalf("lost metadata lineage at %d: %+v", attempt, complete)
		}
		previous = complete.Cursor.Offset
		if complete.Cursor.Offset == int64(b.Len()) {
			break
		}
	}
	if complete.Cursor.Offset != int64(b.Len()) || complete.Verification.Offset != complete.Cursor.Offset || complete.Verification.MAC == "" {
		t.Fatalf("no-evidence EOF unverified: %+v", complete)
	}
	// Restart with only the owner-private checkpoint and a smaller allowance:
	// the verified empty-native lineage must not invoke strict prefix parsing.
	mapped, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 256<<10, map[string]bool{"claude": true}, 1, allowed, 0, nil, progressRoot)
	if err != nil || len(mapped) != 0 || deferred != 1 {
		t.Fatalf("no-evidence restart: %d %d %v", len(mapped), deferred, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(`{"type":"assistant","timestamp":"2026-12-01T12:00:00Z","message":{"id":"m1","role":"assistant"}}` + "\n")
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal("append failed")
	}
	for attempt := 0; attempt < 80; attempt++ {
		mapped, deferred, err = automaticSelectedSourceMapCursorProgress(context.Background(), "", allowance, map[string]bool{"claude": true}, 1, allowed, 0, nil, progressRoot)
		if err != nil || len(mapped) > 0 {
			break
		}
		if deferred != 1 {
			t.Fatal("append lost deferred state")
		}
	}
	if err != nil || len(mapped) != 1 || deferred != 0 {
		t.Fatalf("implicit append: %d %d %v", len(mapped), deferred, err)
	}
	for _, entry := range mapped {
		if entry.NativeSessionID != lineage {
			t.Fatalf("wrong implicit identity: %+v", entry)
		}
	}
	if err := automaticMapLoad(state, &complete); err != nil || !complete.SeedKnown || complete.SessionSeed != lineage || complete.Native != lineage {
		t.Fatalf("append lineage: %+v %v", complete, err)
	}
	// A physical replacement cannot borrow that session seed.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	replacement := strings.Replace(b.String(), lineage, "replacement-xyz", 1) + `{"type":"assistant","timestamp":"2026-12-01T12:00:01Z","message":{"id":"m2","role":"assistant"},"padding":"` + strings.Repeat("x", 256) + `"}` + "\n"
	if err := os.WriteFile(path, []byte(replacement), 0600); err != nil {
		t.Fatal(err)
	}
	var replaced bool
	for attempt := 0; attempt < 80; attempt++ {
		mapped, _, err = automaticSelectedSourceMapCursorProgress(context.Background(), "", allowance, map[string]bool{"claude": true}, 1, allowed, 0, nil, progressRoot)
		if err == nil && len(mapped) == 1 {
			replaced = true
			break
		}
	}
	if !replaced {
		_ = automaticMapLoad(state, &complete)
		t.Fatalf("replacement map: %d %v checkpoint=%+v", len(mapped), err, complete)
	}
	for _, entry := range mapped {
		if entry.NativeSessionID != "replacement-xyz" {
			t.Fatalf("replacement borrowed seed: %+v", entry)
		}
	}
	if err := automaticMapLoad(state, &complete); err != nil || complete.SessionSeed != "replacement-xyz" {
		t.Fatalf("replacement seed: %+v %v", complete, err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"progress","sessionId":"short"}`+"\n"+`{"type":"assistant","timestamp":"2026-12-01T12:00:02Z","message":{"id":"m3","role":"assistant"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mapped, _, err = automaticSelectedSourceMapCursorProgress(context.Background(), "", allowance, map[string]bool{"claude": true}, 1, allowed, 0, nil, progressRoot)
	if err != nil || len(mapped) != 1 {
		t.Fatalf("short replacement: %d %v", len(mapped), err)
	}
	for _, entry := range mapped {
		if entry.NativeSessionID != "short" {
			t.Fatalf("short replacement borrowed seed: %+v", entry)
		}
	}
}

func TestAutomaticMapCursorProofIOFailurePreservesCheckpoint(t *testing.T) {
	root, path, allowed := mapCursorFixture(t)
	if _, _, err := mapCursorSelect(root, allowed); err != nil {
		t.Fatal(err)
	}
	state := automaticMapStatePath(root, "claude\x00"+path)
	var before automaticMapCheckpoint
	if err := automaticMapLoad(state, &before); err != nil || before.Cursor.Offset == 0 || !before.SeedKnown {
		t.Fatalf("missing seed checkpoint: %+v %v", before, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	remaining := int64(32 << 20)
	_, partial, err := automaticMapReadIncrement(context.Background(), root, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}, info, &remaining)
	if err == nil || partial {
		t.Fatalf("transient open failure: partial=%v err=%v", partial, err)
	}
	var after automaticMapCheckpoint
	if err := automaticMapLoad(state, &after); err != nil || after != before {
		t.Fatalf("I/O failure reset seed: before=%+v after=%+v err=%v", before, after, err)
	}
}

func mustReadMap(t *testing.T, path string) []byte {
	t.Helper()
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func TestAutomaticMapCursorCancelledDoesNotPublish(t *testing.T) {
	root, _, allowed := mapCursorFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, _, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 1, allowed, 0, nil, root)
	if err == nil || got != nil {
		t.Fatalf("cancelled map %d %v", len(got), err)
	}
}

func TestAutomaticMapCursorDeadlineRetainsOnlyCompletedSource(t *testing.T) {
	root, first, allowed := mapCursorFixture(t)
	if err := os.WriteFile(first, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"first","message":{"role":"user"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(filepath.Dir(first), "second.jsonl")
	if err := os.WriteFile(second, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"second","message":{"role":"user"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	allowed["claude\x00"+second] = true
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(first, old, old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	calls := 0
	got, deferred, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 32, allowed, 0, func(e attributionsource.Entry) (bool, error) {
		calls++
		// The first two calls filter markers; the next two select sources.
		if calls == 4 {
			<-ctx.Done()
		}
		return false, nil
	}, root)
	if err != nil || deferred != 1 || len(got) != 1 || got[automaticSourceAlias("claude", first)].NativeSessionID != "first" {
		t.Fatalf("deadline must keep only verified first source: count=%d deferred=%d err=%v", len(got), deferred, err)
	}
	if _, included := got[automaticSourceAlias("claude", second)]; included {
		t.Fatal("unfinished source entered map")
	}
	// Exercise the normal sync's next boundary: the selected map can be
	// sealed for preparation even though the overall run stays deferred.
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := automaticPrivateInput(filepath.Dir(root), "selected-source-map.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	var downstream map[string]attributionsource.Entry
	if err := json.Unmarshal(mustReadMap(t, sealed), &downstream); err != nil || len(downstream) != 1 || downstream[automaticSourceAlias("claude", first)].NativeSessionID != "first" {
		t.Fatalf("verified source did not reach preparation: count=%d err=%v", len(downstream), err)
	}
}

func TestAutomaticMapCursorDeadlineUnknownOpenCodeSessions(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "matching-progress")
	t.Setenv("CODEX_HOME", filepath.Join(base, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(base, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(base, "absent-opencode"))
	first := filepath.Join(base, "codex", "sessions", "2026", "12", "01", "rollout-first.jsonl")
	second := filepath.Join(base, "codex", "sessions", "2026", "12", "01", "rollout-second.jsonl")
	for _, path := range []string{first, second} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(first, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"codex-native"}}`+"\n"+`{"type":"event_msg","timestamp":"2026-12-01T10:00:00Z","payload":{"type":"user_message","text":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"second"}}`+"\n"+`{"type":"event_msg","timestamp":"2026-12-01T10:00:00Z","payload":{"type":"user_message","text":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"codex\x00" + first: true, "codex\x00" + second: true}
	// The cursor admits this SQLite source, but its native session count is
	// not known until the pinned reader runs after the JSONL loop.
	allowed["opencode\x00"+filepath.Join(base, "opencode.db")] = true
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(first, old, old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	calls := 0
	got, deferred, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"codex": true, "claude": true, "opencode": true}, 32, allowed, 0, func(attributionsource.Entry) (bool, error) {
		calls++
		if calls == 4 {
			<-ctx.Done()
		}
		return false, nil
	}, root)
	if err != nil || deferred != -1 || len(got) != 1 || got[automaticSourceAlias("codex", first)].NativeSessionID != "codex-native" {
		t.Fatalf("deadline must retain verified Codex and unknown cardinality: map=%+v deferred=%d err=%v", got, deferred, err)
	}
	var out bytes.Buffer
	if code := automaticIdleDeferredSyncReport(&out, deferred, "sources_deferred_retryable"); code != 1 || strings.Contains(out.String(), "deferred_sources") || strings.Contains(out.String(), "-1") || !strings.Contains(out.String(), `"state":"partial"`) {
		t.Fatalf("unknown count must be partial without an exact total: %s", out.String())
	}
	out.Reset()
	if code := automaticDeferredSyncReport(&out, deferred); code != 1 || strings.Contains(out.String(), "deferred_sources") || strings.Contains(out.String(), "-1") || !strings.Contains(out.String(), `"state":"partial"`) {
		t.Fatalf("selection-only report leaked unknown count: %s", out.String())
	}
}

func TestAutomaticDeferredReportsRetainExactCountWithoutOpenCode(t *testing.T) {
	for _, report := range []func(io.Writer, int) int{
		func(w io.Writer, n int) int {
			return automaticIdleDeferredSyncReport(w, n, "sources_deferred_retryable")
		},
		automaticDeferredSyncReport,
	} {
		var out bytes.Buffer
		if code := report(&out, 2); code != 1 || !strings.Contains(out.String(), `"deferred_sources":2`) {
			t.Fatalf("known count must remain exact: %s", out.String())
		}
	}
}

func TestAutomaticMapCursorDeadlineRejectsChangedCompletedSource(t *testing.T) {
	root, first, allowed := mapCursorFixture(t)
	if err := os.WriteFile(first, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"first","message":{"role":"user"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(filepath.Dir(first), "second.jsonl")
	if err := os.WriteFile(second, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"second","message":{"role":"user"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	allowed["claude\x00"+second] = true
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(first, old, old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	calls := 0
	got, _, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 32, allowed, 0, func(attributionsource.Entry) (bool, error) {
		calls++
		if calls == 4 {
			f, e := os.OpenFile(first, os.O_APPEND|os.O_WRONLY, 0600)
			if e != nil {
				return false, e
			}
			_, e = f.WriteString("changed\n")
			if closeErr := f.Close(); e == nil {
				e = closeErr
			}
			if e != nil {
				return false, e
			}
			<-ctx.Done()
		}
		return false, nil
	}, root)
	if err == nil || got != nil {
		t.Fatalf("changed completed source was retained: count=%d err=%v", len(got), err)
	}
}

func TestAutomaticMapCursorManualCancellationStillFailsClosed(t *testing.T) {
	root, first, allowed := mapCursorFixture(t)
	if err := os.WriteFile(first, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"first","message":{"role":"user"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(filepath.Dir(first), "second.jsonl")
	if err := os.WriteFile(second, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"second","message":{"role":"user"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	allowed["claude\x00"+second] = true
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(first, old, old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	got, _, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 32, allowed, 0, func(attributionsource.Entry) (bool, error) {
		calls++
		if calls == 4 {
			cancel()
		}
		return false, nil
	}, root)
	if err == nil || got != nil {
		t.Fatalf("manual cancellation retained map: count=%d err=%v", len(got), err)
	}
}

func TestAutomaticSingleCodexPartialReadDoesNotShareMappingBudget(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "absent-claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	base := filepath.Join(root, "codex", "sessions", "2026", "12", "01")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(base, "small.jsonl")
	large := filepath.Join(base, "large.jsonl")
	if err := os.WriteFile(small, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"small-native"}}`+"\n"+`{"type":"event_msg","timestamp":"2026-12-01T10:00:01Z","payload":{"type":"user_message","message":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(small, old, old); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"large-native"}}` + "\n")
	for i := 0; i < 10001; i++ {
		fmt.Fprintf(&b, `{"type":"event_msg","timestamp":"2026-12-01T10:00:00Z","payload":{"type":"user_message","text":"synthetic-%05d"}}`+"\n", i)
	}
	if b.Len() <= 1<<20 {
		t.Fatal("partial-read fixture too small")
	}
	if err := os.WriteFile(large, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	progress := filepath.Join(root, "matching-progress")
	allowed := map[string]bool{"codex\x00" + large: true, "codex\x00" + small: true}
	selectMap := func() (map[string]attributionsource.Entry, int, error) {
		return automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"codex": true}, 1, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, progress)
	}
	first, deferred, err := selectMap()
	if err != nil || len(first) != 0 || deferred != 2 {
		t.Fatalf("partial source shared first mapping attempt: entries=%d deferred=%d err=%v", len(first), deferred, err)
	}
	if _, err := os.Stat(automaticMapStatePath(progress, "codex\x00"+small)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second source read on partial-first invocation: %v", err)
	}
	second, deferred, err := selectMap()
	if err != nil || len(second) != 1 || deferred != 1 || second[automaticSourceAlias("codex", small)].NativeSessionID != "small-native" {
		t.Fatalf("independent source did not advance: entries=%d deferred=%d err=%v", len(second), deferred, err)
	}
}

func TestAutomaticMapCursorCodexLargeResume(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "absent-claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	path := filepath.Join(root, "codex", "sessions", "2026", "12", "01", "large.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"codex-native"}}` + "\n")
	for i := 0; i < 10001; i++ {
		fmt.Fprintf(&b, `{"type":"event_msg","timestamp":"2026-12-01T10:00:00Z","payload":{"type":"user_message","text":"synthetic-%05d"}}`+"\n", i)
	}
	if b.Len() <= 1<<20 {
		t.Fatal("Codex fixture too small")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"codex\x00" + path: true}
	selectMap := func() (map[string]attributionsource.Entry, int, error) {
		return automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"codex": true}, 1, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, filepath.Join(root, "progress"))
	}
	first, deferred, err := selectMap()
	if err != nil || len(first) != 0 || deferred != 1 {
		t.Fatalf("first %d %d %v", len(first), deferred, err)
	}
	var checkpoint automaticMapCheckpoint
	state := automaticMapStatePath(filepath.Join(root, "progress"), "codex\x00"+path)
	if err := automaticMapLoad(state, &checkpoint); err != nil || checkpoint.Cursor.Offset == 0 || checkpoint.Verification.Offset != checkpoint.Cursor.Offset || checkpoint.Verification.MAC == "" {
		t.Fatalf("Codex cursor/proof not atomic: %+v %v", checkpoint, err)
	}
	for _, forbidden := range []string{path, "synthetic-00000", "session_meta"} {
		if strings.Contains(string(mustReadMap(t, state)), forbidden) {
			t.Fatal("private source data in proof checkpoint")
		}
	}
	// A legacy cursor without a proof must gain bounded verification progress
	// across restarts even when its prefix exceeds the invocation allowance.
	checkpoint.Verification = ai.ClockoliJSONLVerification{}
	if err := automaticMapSave(filepath.Join(root, "progress"), state, checkpoint); err != nil {
		t.Fatal(err)
	}
	var second map[string]attributionsource.Entry
	for i := 0; i < 20; i++ {
		second, _, err = automaticSelectedSourceMapCursorProgress(context.Background(), "", 256<<10, map[string]bool{"codex": true}, 1, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, filepath.Join(root, "progress"))
		if err != nil || len(second) != 0 {
			break
		}
		var next automaticMapCheckpoint
		if err := automaticMapLoad(state, &next); err != nil || next.Verification.Offset <= checkpoint.Verification.Offset || next.Cursor != checkpoint.Cursor {
			t.Fatalf("bounded verification did not progress: %+v %v", next, err)
		}
		checkpoint = next
	}
	if err != nil || len(second) != 1 {
		t.Fatalf("resume %d %v", len(second), err)
	}
	for _, e := range second {
		if e.NativeSessionID != "codex-native" {
			t.Fatalf("bad Codex identity %+v", e)
		}
	}
	// A forged continuation must discard the old generation before any
	// replay; even a deferred strict fallback may not retain its native ID.
	if err := automaticMapLoad(state, &checkpoint); err != nil {
		t.Fatal(err)
	}
	checkpoint.Verification.MAC = strings.Repeat("0", 64)
	if err := automaticMapSave(filepath.Join(root, "progress"), state, checkpoint); err != nil {
		t.Fatal(err)
	}
	_, deferred, err = automaticSelectedSourceMapCursorProgress(context.Background(), "", 256<<10, map[string]bool{"codex": true}, 1, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, filepath.Join(root, "progress"))
	if err != nil || deferred != 1 {
		t.Fatalf("forged proof fallback %d %v", deferred, err)
	}
	if err := automaticMapLoad(state, &checkpoint); err != nil || checkpoint.Native != "" || checkpoint.Cursor.Offset != 0 || checkpoint.Verification.MAC != "" {
		t.Fatalf("stale identity survived forged proof: %+v %v", checkpoint, err)
	}
}

func TestAutomaticMapDefersOversizedCodexWithoutBlockingIndependentSource(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "codex", "sessions", "2026", "12", "01")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	large := filepath.Join(base, "large.jsonl")
	file, err := os.OpenFile(large, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(65 << 20); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(base, "small.jsonl")
	if err := os.WriteFile(small, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"small-session"}}`+"\n"+`{"type":"event_msg","timestamp":"2026-12-01T10:00:01Z","payload":{"type":"user_message","text":"synthetic task"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tie := time.Unix(1800000000, 0)
	for _, name := range []string{large, small} {
		if err := os.Chtimes(name, tie, tie); err != nil {
			t.Fatal(err)
		}
	}
	allowed := map[string]bool{"codex\x00" + large: true, "codex\x00" + small: true}
	got, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"codex": true}, 1, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, filepath.Join(root, "progress"))
	if err != nil || len(got) != 1 || deferred != 1 || got[automaticSourceAlias("codex", small)].NativeSessionID != "small-session" {
		t.Fatalf("independent source blocked: count=%d deferred=%d err=%v", len(got), deferred, err)
	}
}

func TestAutomaticMapAgedRotationWithSustainedNewSources(t *testing.T) {
	root, path, allowed := mapCursorFixture(t)
	// Keep the large source older than each new source; each invocation should
	// make progress on the recent source and reserve the aged slot fairly.
	old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		recent := filepath.Join(filepath.Dir(path), fmt.Sprintf("recent-%d.jsonl", i))
		if err := os.WriteFile(recent, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"recent","message":{"role":"user"}}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		allowed["claude\x00"+recent] = true
		got, _, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"claude": true}, 2, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, root)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && len(got) == 0 {
			t.Fatal("recent source blocked by large backlog")
		}
	}
	var saved automaticMapCheckpoint
	if err := automaticMapLoad(automaticMapStatePath(root, "claude\x00"+path), &saved); err != nil || saved.Cursor.Offset == 0 {
		t.Fatalf("aged source starved: %+v %v", saved, err)
	}
}

func TestAutomaticMapAgedCohortCannotBeStarvedByNewPaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private-progress")
	var sources []ai.LocalActivitySource
	old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		path := filepath.Join(filepath.Dir(root), fmt.Sprintf("z-old-%d.jsonl", i))
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path})
	}
	for i := 0; i < 3; i++ {
		if i > 0 {
			path := filepath.Join(filepath.Dir(root), fmt.Sprintf("a-new-%d.jsonl", i))
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			future := time.Now().Add(time.Hour)
			if err := os.Chtimes(path, future, future); err != nil {
				t.Fatal(err)
			}
			sources = append(sources, ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path})
		}
		ordered, err := automaticMapAgedRotation(root, sources)
		if err != nil || ordered[0].Path != sources[i].Path {
			t.Fatalf("aged source %d starved: %v", i, err)
		}
	}
}
