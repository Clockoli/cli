package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestClaudePhysicalIDsAndRawIdentityValidation(t *testing.T) {
	first := `{"type":"progress","sessionId":"a"}` + "\n"
	for _, bad := range []string{`"sessionId":null`, `"sessionId":""`, `"sessionId":3`, `"sessionId":{}`, `"sessionId":"a","sessionId":"a"`, `"sessionId":"","sessionId":"a"`, `"sessionId":"b","sessionId":"a"`} {
		t.Run(bad, func(t *testing.T) {
			line := `{"type":"progress",` + bad + `}` + "\n"
			source := localClaudeFixture(t, first+line)
			got, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
			if !errors.Is(err, ErrClockoliJSONLCallback) || got.Cursor.Offset != int64(len(first)) || got.SessionSeed != "a" {
				t.Fatalf("invalid ID accepted: %+v %v", got, err)
			}
			sum := sha256.Sum256([]byte(first + line))
			prefix := ClockoliJSONLCursor{Offset: int64(len(first + line)), SourceSize: int64(len(first + line)), PrefixSHA256: hex.EncodeToString(sum[:])}
			_, err = ReadLocalClaudeSource(context.Background(), source, prefix)
			if !errors.Is(err, ErrClockoliJSONLCallback) {
				t.Fatalf("invalid committed prefix accepted: %v", err)
			}
		})
	}
	source := localClaudeFixture(t, first+`{"type":"progress","sessionId":"b"}`+"\n"+`{"type":"progress","sessionId":"a"}`+"\n"+`{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user"}}`+"\n")
	got, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || !got.MixedNativeIDs || got.SessionSeed != "a" || len(got.Records) != 1 {
		t.Fatalf("metadata-only A-B-A hidden: %+v %v", got, err)
	}
	resumed, err := ReadLocalClaudeSource(context.Background(), source, got.Cursor)
	if err != nil || !resumed.MixedNativeIDs || len(resumed.Records) != 0 {
		t.Fatalf("strict committed-prefix reconstruction lost mixed evidence: %+v %v", resumed, err)
	}
	encoded, err := json.Marshal(got)
	if err != nil || strings.Contains(string(encoded), "MixedNativeIDs") || strings.Contains(string(encoded), "mixed_native") {
		t.Fatalf("physical ID evidence serialized: %s %v", encoded, err)
	}
}
