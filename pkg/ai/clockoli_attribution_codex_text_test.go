package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func codexTextFixture(t *testing.T, lines ...string) LocalActivitySource {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}
}

const textMeta = `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"session","source":"vscode"}}`
const textStart = `{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"turn"}}`
const textEnd = `{"type":"event_msg","timestamp":"2026-11-25T10:00:04Z","payload":{"type":"task_complete","turn_id":"turn"}}`

func textUser(s string) string {
	b, _ := json.Marshal(s)
	return `{"type":"response_item","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + string(b) + `}]}}`
}

func TestCodexTextNativeAssociationRestartAndPrivacy(t *testing.T) {
	source := codexTextFixture(t, textMeta, textStart, textUser("Исправь синхронизацию задач и проверь отчёт; token=topsecret /Users/test/private/file.go"), textEnd, textUser("fix orphan"))
	first, err := readCodexDirectUserContextWithReader(context.Background(), source, ClockoliJSONLCursor{}, func(ctx context.Context, p string, c ClockoliJSONLCursor, cb func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithBudget(ctx, p, c, cb, clockoliJSONLBudget{Records: 3, Bytes: 1 << 20})
	})
	if !errors.Is(err, ErrClockoliJSONLBudget) || !first.Partial || len(first.Records) != 2 {
		t.Fatalf("first: %v %+v", err, first)
	}
	second, err := ReadCodexDirectUserContext(context.Background(), source, first.Cursor)
	if err != nil || len(second.Records) != 2 {
		t.Fatalf("second: %v %+v", err, second)
	}
	contexts := CodexDirectUserContexts("source", append(first.Records, second.Records...))
	if len(contexts) != 2 || contexts[0].Status != "complete" || contexts[0].TurnID != "turn" || contexts[1].Status != "unresolved" || contexts[1].TurnID != "" {
		t.Fatalf("association: %+v", contexts)
	}
	want, err := time.Parse(time.RFC3339, "2026-11-25T10:00:02Z")
	if err != nil || contexts[0].TimestampMS != want.UnixMilli() || contexts[1].TimestampMS != want.UnixMilli() {
		t.Fatal("native direct-user timestamp was not retained for retrospective matching")
	}
	if !strings.Contains(contexts[0].Text, "синхронизацию") || strings.Contains(contexts[0].Text, "topsecret") || strings.Contains(contexts[0].Text, "/Users/") {
		t.Fatalf("redaction failed: %q", contexts[0].Text)
	}
	b, _ := json.Marshal(struct {
		Read     CodexDirectUserRead      `json:"read"`
		Contexts []CodexDirectUserContext `json:"contexts"`
	}{second, contexts})
	for _, forbidden := range []string{"session", "turn", "orphan", "синхронизацию", "topsecret", source.Path, "source"} {
		if strings.Contains(string(b), forbidden) {
			t.Fatalf("JSON leaked %q: %s", forbidden, b)
		}
	}
}

func TestCodexTextRejectsMissingNativeTimestamp(t *testing.T) {
	message := strings.Replace(textUser("Fix synthetic task"), `"timestamp":"2026-11-25T10:00:02Z",`, "", 1)
	source := codexTextFixture(t, textMeta, textStart, message, textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial || len(read.Records) != 1 {
		t.Fatal("missing native time was accepted as complete task evidence")
	}
}

func TestCodexDirectActionsPreserveOnlyCanonicalReferences(t *testing.T) {
	const target = "https://github.com/acme/stream/issues/42"
	source := codexTextFixture(t, textMeta, textStart, textUser("Fix "+target+"?view=1.\n```\nFix https://github.com/acme/stream/issues/99\n```\n> Fix https://github.com/acme/stream/issues/98"), textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	contexts := CodexDirectUserContexts("opaque-source", read.Records)
	if len(contexts) != 1 || len(contexts[0].ActionReferences) != 1 || contexts[0].ActionReferences[0] != target {
		t.Fatal("direct URL instruction not retained narrowly or quoted/code reference was accepted")
	}
	if strings.Contains(contexts[0].Text, target) {
		t.Fatal("private task URL entered provider evidence")
	}
	b, _ := json.Marshal(contexts)
	if strings.Contains(string(b), target) {
		t.Fatal("transient action reference serialized")
	}
}

func TestCodexTextRejectsNonhumanContentAndLongPrompt(t *testing.T) {
	prompt := strings.Repeat("preface filler. ", 100) + "Исправь отчёт по задачам. " + strings.Repeat("trailing filler. ", 100)
	source := codexTextFixture(t, textMeta, textStart,
		`{"type":"response_item","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"assistant leak"}]}}`,
		`{"type":"response_item","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"function_call","name":"shell","arguments":"tool leak"}}`,
		textUser("```go\nsecretSourceCode()\n```\n> quoted error secretQuotedError\n"+prompt), textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := CodexDirectUserContexts("a", read.Records)
	if len(ctx) != 1 || !strings.Contains(ctx[0].Text, "Исправь отчёт") || len([]rune(ctx[0].Text)) > 1024 {
		t.Fatalf("missing bounded useful excerpt: %+v", ctx)
	}
	for _, bad := range []string{"secretSourceCode", "secretQuotedError", "assistant leak", "tool leak"} {
		if strings.Contains(ctx[0].Text, bad) {
			t.Fatalf("leak %q", bad)
		}
	}
}

func TestCodexTextLanguageIndependentAndTechnicalContext(t *testing.T) {
	for _, request := range []string{
		"Bitte die Abrechnung prüfen und `Worker.currentOffsets` bei 'timeout waiting for lock' berücksichtigen.",
		"Corrige el cálculo de facturas y conserva el estado al reiniciar.",
		"請檢查發票與任務報告的同步狀態。",
		"Investigate the invoice discrepancy in the weekly report.",
	} {
		source := codexTextFixture(t, textMeta, textStart, textUser(request), textEnd)
		read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
		if err != nil {
			t.Fatal(err)
		}
		contexts := CodexDirectUserContexts("synthetic", read.Records)
		if len(contexts) != 1 || contexts[0].Text != request || contexts[0].Truncated {
			t.Fatalf("lost meaningful direct request: %+v", contexts)
		}
	}
}

func TestCodexTextMiddleExcerptReportsPartialContext(t *testing.T) {
	request := strings.Repeat("boilerplate background. ", 100) + "Veuillez corriger la facturation et vérifier les heures de la tâche. " + strings.Repeat("boilerplate background. ", 100)
	source := codexTextFixture(t, textMeta, textStart, textUser(request), textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	contexts := CodexDirectUserContexts("synthetic", read.Records)
	if len(contexts) != 1 || !strings.Contains(contexts[0].Text, "Veuillez corriger la facturation") || !contexts[0].Truncated || len([]rune(contexts[0].Text)) > 1024 {
		t.Fatalf("lost middle excerpt or partial marker: %+v", contexts)
	}
}

func TestCodexTextRejectsSyntheticUserRoleMessages(t *testing.T) {
	source := codexTextFixture(t, textMeta, textStart,
		textUser("[System:] generated context, not a direct request"),
		textUser("# AGENTS.md instructions\nFix the generated task"),
		textUser("[Your active task list was preserved across context compression]\nFix inherited task"),
		textUser("[ASYNC DELEGATION BATCH COMPLETE] reviewer relay"),
		textUser("Investigate the invoice discrepancy"), textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	contexts := CodexDirectUserContexts("synthetic", read.Records)
	if len(contexts) != 1 || contexts[0].Text != "Investigate the invoice discrepancy" {
		t.Fatalf("synthetic role promoted to direct request: %+v", contexts)
	}
}

func TestCodexTextFailClosedOnDelegationConflictAndReplacement(t *testing.T) {
	child := codexTextFixture(t, `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"child","source":{"subagent":{"thread_spawn":{"parent_thread_id":"parent"}}}}}`, textStart, textUser("delegated copied instruction"), textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), child, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 0 {
		t.Fatalf("delegated accepted: %v %+v", err, read)
	}
	root := codexTextFixture(t, textMeta, textStart, textUser("fix candidate"), `{"type":"event_msg","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"task_started","turn_id":"other"}}`, textEnd)
	read, err = ReadCodexDirectUserContext(context.Background(), root, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := CodexDirectUserContexts("a", read.Records)
	if len(ctx) != 1 || ctx[0].Status != "conflict" || ctx[0].TurnID != "" {
		t.Fatalf("conflict: %+v", ctx)
	}
	replacement := strings.ReplaceAll(textUser("fix candidate"), "fix candidate", "fix replacement")
	if err := os.WriteFile(root.Path, []byte(strings.Join([]string{textMeta, textStart, replacement, textEnd}, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := ReadCodexDirectUserContext(context.Background(), root, read.Cursor)
	if err != nil || !next.Reset || !strings.Contains(CodexDirectUserContexts("a", next.Records)[0].Text, "replace") {
		t.Fatalf("reset: %v %+v", err, next)
	}
}

func TestCodexTextMalformedOversizedAndTail(t *testing.T) {
	source := codexTextFixture(t, textMeta, textStart, textUser("fix first"), `{not json}`, textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial || len(read.Records) != 2 {
		t.Fatalf("malformed: %v %+v", err, read)
	}
	again, err := ReadCodexDirectUserContext(context.Background(), source, read.Cursor)
	if !errors.Is(err, ErrClockoliJSONLCallback) || len(again.Records) != 0 || again.Cursor.Offset != read.Cursor.Offset {
		t.Fatalf("malformed retry: %v %+v", err, again)
	}
	if err := os.WriteFile(source.Path, []byte(strings.Join([]string{textMeta, textStart, textUser("fix first"), textEnd}, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	repaired, err := ReadCodexDirectUserContext(context.Background(), source, read.Cursor)
	if err != nil || !repaired.Reset {
		t.Fatalf("repair: %v %+v", err, repaired)
	}
	if err := os.WriteFile(source.Path, []byte(textMeta+"\n"+strings.Repeat("x", maxTranscriptLineSize+1)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oversized, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLLineTooLong) || !oversized.Partial || oversized.Cursor.Offset != int64(len(textMeta)+1) {
		t.Fatalf("oversized: %v %+v", err, oversized)
	}
}

func TestCodexTextAppendAndAbortedTurn(t *testing.T) {
	source := codexTextFixture(t, textMeta, textStart, textUser("fix first task"))
	first, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || first.Partial || len(first.Records) != 2 {
		t.Fatalf("first: %v %+v", err, first)
	}
	appendix := textEnd + "\n" + `{"type":"event_msg","timestamp":"2026-11-25T10:00:05Z","payload":{"type":"task_started","turn_id":"second"}}` + "\n" + textUser("fix second task") + "\n" + `{"type":"event_msg","timestamp":"2026-11-25T10:00:06Z","payload":{"type":"turn_aborted","turn_id":"second"}}`
	f, err := os.OpenFile(source.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(appendix); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	partial, err := ReadCodexDirectUserContext(context.Background(), source, first.Cursor)
	if err != nil || !partial.Partial || len(partial.Records) != 3 {
		t.Fatalf("tail: %v %+v", err, partial)
	}
	ctx := CodexDirectUserContexts("a", append(first.Records, partial.Records...))
	if len(ctx) != 2 || ctx[0].Status != "complete" || ctx[1].Status != "incomplete" {
		t.Fatalf("partial lifecycle: %+v", ctx)
	}
	f, err = os.OpenFile(source.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	last, err := ReadCodexDirectUserContext(context.Background(), source, partial.Cursor)
	if err != nil || last.Partial || len(last.Records) != 1 {
		t.Fatalf("final append: %v %+v", err, last)
	}
	ctx = CodexDirectUserContexts("a", append(append(first.Records, partial.Records...), last.Records...))
	if len(ctx) != 2 || ctx[0].Status != "complete" || ctx[1].Status != "aborted" {
		t.Fatalf("mixed turns: %+v", ctx)
	}
}

func TestCodexTextNativeEchoDeduplicated(t *testing.T) {
	source := codexTextFixture(t, textMeta, textStart,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"user_message","message":"fix duplicate task"}}`,
		textUser("fix duplicate task"), textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := CodexDirectUserContexts("source", read.Records)
	if len(ctx) != 1 || ctx[0].Status != "complete" {
		t.Fatalf("duplicate native echo: %+v", ctx)
	}
}

func TestCodexSyntheticUserRoleRetainsCollectorIdentityWithoutText(t *testing.T) {
	source := codexTextFixture(t, textMeta, textStart,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"user_message","message":"[CONTEXT COMPACTION — REFERENCE ONLY] Earlier activity must not be inferred"}}`,
		`{"type":"response_item","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"message","role":"user","content":[{"type":"input_image","text":"not an instruction"}]}}`,
		textUser("Fix synthetic task"), textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 5 {
		t.Fatalf("synthetic collector identity omitted: rows=%d err=%v", len(read.Records), err)
	}
	contexts := CodexDirectUserContextsIncludingEchoes("source", read.Records)
	if len(contexts) != 3 || contexts[0].Text != "" || contexts[1].Text != "" || contexts[2].Text != "Fix synthetic task" {
		t.Fatalf("synthetic text was exposed or later request lost: rows=%d", len(contexts))
	}
}

func TestCodexTextNoExcerptRetainsIdentityWithoutIndexingOrLeaking(t *testing.T) {
	const fenced = "~~~go\nPRIVATE-CANARY()\n~~~"
	source := codexTextFixture(t, textMeta, textStart,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"user_message","message":"~~~go\nPRIVATE-CANARY()\n~~~"}}`,
		textUser(fenced), textUser("Fix synthetic task"), textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 5 {
		t.Fatalf("read: %v %+v", err, read)
	}
	contexts := CodexDirectUserContextsIncludingEchoes("source", read.Records)
	if len(contexts) != 3 || contexts[0].Text != "" || contexts[0].Duplicate || contexts[1].Text != "" || !contexts[1].Duplicate || contexts[2].Text != "Fix synthetic task" {
		t.Fatalf("identities/echo/order: %+v", contexts)
	}
	if contexts[0].Offset == contexts[1].Offset || contexts[1].Offset == contexts[2].Offset || contexts[0].TimestampMS == 0 || contexts[1].TimestampMS == 0 {
		t.Fatal("missing native event identities")
	}
	indexed := CodexDirectUserContexts("source", read.Records)
	if len(indexed) != 1 || indexed[0].Text != "Fix synthetic task" {
		t.Fatalf("empty text entered lexical index: %+v", indexed)
	}
	serialized, err := json.Marshal(struct {
		Read     CodexDirectUserRead      `json:"read"`
		Contexts []CodexDirectUserContext `json:"contexts"`
	}{read, contexts})
	if err != nil || strings.Contains(string(serialized), "PRIVATE-CANARY") {
		t.Fatal("fenced code serialized")
	}
}

func TestCodexTextNoExcerptEchoReverseSourceOrder(t *testing.T) {
	const fenced = "~~~go\nPRIVATE-CANARY()\n~~~"
	source := codexTextFixture(t, textMeta, textStart, textUser(fenced),
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"user_message","message":"~~~go\nPRIVATE-CANARY()\n~~~"}}`, textEnd)
	read, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	contexts := CodexDirectUserContextsIncludingEchoes("source", read.Records)
	if len(contexts) != 2 || contexts[0].Duplicate || !contexts[1].Duplicate || contexts[0].Text != "" || contexts[1].Text != "" || contexts[0].Offset >= contexts[1].Offset || contexts[0].TimestampMS >= contexts[1].TimestampMS {
		t.Fatalf("reverse echo lost native ordering/identity: %+v", contexts)
	}
}

func TestCodexTextInvalidHeaderAndRedaction(t *testing.T) {
	bad := codexTextFixture(t, `{bad json}`, textStart, textUser("fix hidden"))
	read, err := ReadCodexDirectUserContext(context.Background(), bad, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial || read.Cursor.Offset != 0 || len(read.Records) != 0 {
		t.Fatalf("invalid header: %v %+v", err, read)
	}
	root := codexTextFixture(t, textMeta, textStart, textUser("Fix report token=topsecret at /Users/private/work/file.go and email bob@example.com"), textEnd)
	read, err = ReadCodexDirectUserContext(context.Background(), root, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := CodexDirectUserContexts("a", read.Records)
	if len(ctx) != 1 || !strings.Contains(ctx[0].Text, "[REDACTED]") || !strings.Contains(ctx[0].Text, "[REDACTED_PATH]") || strings.Contains(ctx[0].Text, "topsecret") || strings.Contains(ctx[0].Text, "/Users/") || strings.Contains(ctx[0].Text, "bob@example.com") {
		t.Fatalf("redaction boundary: %+v", ctx)
	}
}

func TestCodexTextRejectsChangedPathAndCopiedContinuation(t *testing.T) {
	source := codexTextFixture(t, textMeta, textStart, textUser("fix real request"), textEnd)
	reader := func(ctx context.Context, p string, c ClockoliJSONLCursor, cb func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		result, err := ReadClockoliJSONLSource(ctx, p, c, cb)
		alternate := p + ".replacement"
		b, _ := os.ReadFile(p)
		if writeErr := os.WriteFile(alternate, b, 0600); writeErr != nil {
			return result, writeErr
		}
		if renameErr := replacePinnedFixture(alternate, p); renameErr != nil {
			return result, renameErr
		}
		return result, err
	}
	read, err := readCodexDirectUserContextWithReader(context.Background(), source, ClockoliJSONLCursor{}, reader)
	if err == nil || !read.Partial || len(read.Records) != 0 || read.Cursor != (ClockoliJSONLCursor{}) {
		t.Fatalf("changed path published evidence: %v %+v", err, read)
	}
	copyMeta := strings.Replace(textMeta, `"source":"vscode"`, `"source":"vscode","forked_from_id":"parent"`, 1)
	copy := codexTextFixture(t, copyMeta, textStart, textUser("fix copied context"), textEnd)
	got, err := ReadCodexDirectUserContext(context.Background(), copy, ClockoliJSONLCursor{})
	if err != nil || len(got.Records) != 0 {
		t.Fatalf("copied continuation accepted: %v %+v", err, got)
	}
}
