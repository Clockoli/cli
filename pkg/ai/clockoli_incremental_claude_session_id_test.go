package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"testing"
)

func TestClaudeExplicitEmptySessionIDRejectsFirstAndInheritedLine(t *testing.T) {
	bad := `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","sessionId":"","usage":{"output_tokens":7},"message":{"id":"m","role":"assistant","usage":{"output_tokens":3}}}` + "\n"
	for _, tc := range []struct{ name, prefix string }{
		{"first", ""},
		{"after-known", `{"type":"progress","sessionId":"known"}` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := localClaudeFixture(t, tc.prefix+bad)
			got, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
			if !errors.Is(err, ErrClockoliJSONLCallback) || !got.Partial || got.Cursor.Offset != int64(len(tc.prefix)) || len(got.Records) != 0 {
				t.Fatalf("explicit empty ID accepted: %+v %v", got, err)
			}
		})
	}
}

func TestClaudeExplicitEmptyIDInCommittedPrefixCannotSeedResume(t *testing.T) {
	bad := `{"type":"progress","sessionId":"known"}` + "\n" + `{"type":"progress","sessionId":""}` + "\n"
	source := localClaudeFixture(t, bad+`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"id":"m","role":"assistant"}}`+"\n")
	sum := sha256.Sum256([]byte(bad))
	cursor := ClockoliJSONLCursor{Offset: int64(len(bad)), SourceSize: int64(len(bad)), PrefixSHA256: hex.EncodeToString(sum[:])}
	got, err := ReadLocalClaudeSource(context.Background(), source, cursor)
	if !errors.Is(err, ErrClockoliJSONLCallback) || !got.Partial || len(got.Records) != 0 {
		t.Fatalf("invalid prefix inherited lineage: %+v %v", got, err)
	}
}

func TestClaudeOmittedSessionIDInheritsWithUsageAndCursor(t *testing.T) {
	first := `{"type":"progress","sessionId":"known"}` + "\n"
	second := `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","usage":{"output_tokens":7},"message":{"id":"m","role":"assistant","usage":{"output_tokens":3}}}` + "\n"
	source := localClaudeFixture(t, first+second)
	initial, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || initial.Partial || len(initial.Records) != 2 || initial.Cursor.Offset != int64(len(first+second)) || initial.SessionSeed != "known" || initial.Records[0].SessionID != "known" || initial.Records[0].Kind != "usage" || initial.Records[0].Usage == nil || *initial.Records[0].Usage.Output != 7 || initial.Records[1].SessionID != "known" || initial.Records[1].Usage == nil || *initial.Records[1].Usage.Output != 3 {
		t.Fatalf("omitted ID lost observations: %+v %v", initial, err)
	}
	third := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"id":"next","role":"assistant"}}` + "\n"
	if err := os.WriteFile(source.Path, []byte(first+second+third), 0600); err != nil {
		t.Fatal(err)
	}
	resumed, err := ReadLocalClaudeSource(context.Background(), source, initial.Cursor)
	if err != nil || resumed.Partial || resumed.Cursor.Offset != int64(len(first+second+third)) || len(resumed.Records) != 1 || resumed.Records[0].SessionID != "known" {
		t.Fatalf("omitted ID failed resume: %+v %v", resumed, err)
	}
}
