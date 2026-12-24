package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCodexOversizedCompactionPreservesFollowingNativeEvidence(t *testing.T) {
	meta := `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"s"}}`
	compact := `{"type":"compacted","timestamp":"2026-11-25T10:00:02Z","payload":{"message":"` + strings.Repeat("x", maxTranscriptLineSize+100) + `","replacement_history":[{"type":"message","role":"user","content":"historical echo"}],"latest_token_usage_record":{"thread_token_usage":{"input_tokens":30,"cached_input_tokens":10,"cache_write_input_tokens":3,"output_tokens":5}}}}`
	end := `{"type":"event_msg","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"task_complete","turn_id":"one"}}`
	source := localCodexFixture(t, meta, `{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"one"}}`, compact, end)
	first, err := ReadLocalCodexSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || first.Partial || first.Cursor.Offset != first.Cursor.SourceSize || len(first.Records) != 3 || first.Records[1].Kind != "compacted" || first.Records[2].Kind != "task_complete" || first.Records[2].Offset <= first.Records[1].Offset {
		t.Fatalf("oversized compaction blocked following evidence: %v %+v", err, first)
	}
	if first.Records[1].Usage == nil || first.Records[1].Usage.Semantics != "cumulative" || first.Records[1].Usage.Input == nil || *first.Records[1].Usage.Input != 20 || first.Records[1].Usage.CacheWrite == nil || *first.Records[1].Usage.CacheWrite != 3 {
		t.Fatal("compaction thread usage was lost")
	}
	encoded, _ := json.Marshal(first)
	if strings.Contains(string(encoded), "historical echo") || strings.Contains(string(encoded), source.Path) {
		t.Fatal("private content persisted")
	}
	appendLine := `{"type":"event_msg","timestamp":"2026-11-25T10:00:04Z","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":4,"output_tokens":2}}}}` + "\n"
	f, e := os.OpenFile(source.Path, os.O_APPEND|os.O_WRONLY, 0)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteString(appendLine); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	late, e := ReadLocalCodexSource(context.Background(), source, first.Cursor)
	if e != nil || len(late.Records) != 1 || late.Records[0].Kind != "token_count" || late.Records[0].Offset != first.Cursor.Offset {
		t.Fatalf("append: %v %+v", e, late)
	}
	rewritten := strings.Replace(compact, `"message":"x`, `"message":"y`, 1)
	if rewritten == compact {
		t.Fatal("synthetic rewrite fixture did not change")
	}
	start := `{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"one"}}`
	if e = os.WriteFile(source.Path, []byte(strings.Join([]string{meta, start, rewritten, end}, "\n")+"\n"+appendLine), 0600); e != nil {
		t.Fatal(e)
	}
	replayed, e := ReadLocalCodexSource(context.Background(), source, late.Cursor)
	if e != nil || !replayed.Reset || len(replayed.Records) != 4 || replayed.Records[1].Kind != "compacted" || replayed.Records[3].Kind != "token_count" {
		t.Fatalf("same-size rewrite: %v %+v", e, replayed)
	}
	if e = os.WriteFile(source.Path, []byte(meta+"\n"+end+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	reset, e := ReadLocalCodexSource(context.Background(), source, replayed.Cursor)
	if e != nil || !reset.Reset || len(reset.Records) != 1 || reset.Records[0].Kind != "task_complete" {
		t.Fatalf("truncate: %v %+v", e, reset)
	}
}

func TestCodexOversizedUnknownRecordFailsClosed(t *testing.T) {
	source := localCodexFixture(t, `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"s"}}`, `{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"user_message","message":"`+strings.Repeat("x", maxTranscriptLineSize+1)+`"}}`, `{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"task_complete","turn_id":"one"}}`)
	got, err := ReadLocalCodexSource(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLLineTooLong) || !got.Partial || got.Cursor.Offset == 0 || len(got.Records) != 0 {
		t.Fatalf("unexpected oversized message acceptance: %v %+v", err, got)
	}
}
