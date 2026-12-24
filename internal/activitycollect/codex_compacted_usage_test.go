package activitycollect

import (
	"context"
	"testing"
)

func TestCodexCompactionPersistsNativeCumulativeUsageOnce(t *testing.T) {
	store, _, source := fixture(t)
	appendLines(t, source.Path,
		meta,
		`{"type":"compacted","timestamp":"2026-01-01T00:00:02Z","payload":{"replacement_history":[{"type":"message","role":"user","content":"historical echo"}],"latest_token_usage_record":{"thread_token_usage":{"input_tokens":30,"cached_input_tokens":10,"cache_write_input_tokens":3,"output_tokens":5}}}}`,
		`{"type":"response_item","timestamp":"2026-01-01T00:00:03Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"new request"}]}}`,
	)
	first, err := Collect(context.Background(), store, source)
	if err != nil || first.Status != "complete" || first.Observations != 2 || first.UsageEvents != 1 {
		t.Fatalf("compaction native evidence missing: %+v %v", first, err)
	}
	before := summary(t, store)
	if before.UsageEvents != 1 || before.Observations != 2 {
		t.Fatalf("compaction usage or following request missing: %+v", before)
	}
	second, err := Collect(context.Background(), store, source)
	after := summary(t, store)
	if err != nil || second.UsageEvents != 0 || after.UsageEvents != before.UsageEvents || after.Observations != before.Observations {
		t.Fatalf("unchanged compacted replay duplicated usage: %+v %+v %v", second, after, err)
	}
}
