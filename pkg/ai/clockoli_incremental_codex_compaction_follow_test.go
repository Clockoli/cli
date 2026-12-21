package ai

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCodexLargeCompactionDirectTextAndBudget(t *testing.T) {
	meta := `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"s","source":"cli"}}`
	start := `{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"one"}}`
	compact := `{"type":"compacted","timestamp":"2026-11-25T10:00:02Z","payload":{"message":"` + strings.Repeat("x", 30*1024*1024) + `","latest_token_usage_record":{"thread_token_usage":{"input_tokens":40,"output_tokens":7}}}}`
	user := `{"type":"event_msg","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"user_message","message":"fix next native task"}}`
	source := localCodexFixture(t, meta, start, compact, user)
	first, err := ReadLocalCodexSourceVerifiedWithBudget(context.Background(), source, ClockoliJSONLCursor{}, ClockoliJSONLVerification{}, nil, 1024)
	if !errors.Is(err, ErrClockoliJSONLBudget) || len(first.Records) != 1 || first.Cursor.Offset != int64(len(meta)+len(start)+2) {
		t.Fatalf("small budget: %v %+v", err, first)
	}
	key := []byte("synthetic-verification-secret-32bytes")
	proof, done, err := VerifyClockoliJSONLPrefixChunk(context.Background(), source.Path, first.Cursor, ClockoliJSONLVerification{}, key, 1024)
	if err != nil || !done {
		t.Fatalf("proof: %v %v", err, done)
	}
	second, err := ReadLocalCodexSourceVerifiedWithBudget(context.Background(), source, first.Cursor, proof, key, 32*1024*1024)
	if err != nil || second.Partial || len(second.Records) != 2 || second.Records[0].Kind != "compacted" || second.Records[1].Kind != "message" || second.Records[1].Offset <= second.Records[0].Offset {
		t.Fatalf("verified follow-on: %v %+v", err, second)
	}
	text, err := ReadCodexDirectUserContext(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || text.Partial || len(text.Records) != 2 || text.Records[1].Kind != "message" || text.Records[1].Text == "" || text.Records[1].Offset != second.Records[1].Offset {
		t.Fatalf("direct user after compaction: %v %+v", err, text)
	}
}
