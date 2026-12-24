package ai

import (
	"context"
	"errors"
	"testing"
)

func TestClaudeCaseFoldedSessionIDAliasesRejectWithoutInheritedIdentity(t *testing.T) {
	prefix := `{"type":"progress","sessionId":"known"}` + "\n"
	for _, tc := range []struct{ name, line string }{
		{"alias-alone", `{"type":"progress","SESSIONID":"other"}`},
		{"escaped-alias", `{"type":"progress","SESSION\u0049D":"other"}`},
		{"alias-null", `{"type":"progress","SessionId":null}`},
		{"canonical-and-alias", `{"type":"progress","sessionId":"known","SessionID":"other"}`},
		{"alias-and-canonical-null", `{"type":"progress","SESSIONID":"other","sessionId":null}`},
		{"usage-alias", `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","SESSIONID":"other","usage":{"output_tokens":7},"message":{"id":"m","role":"assistant"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, preceding := range []string{"", prefix} {
				source := localClaudeFixture(t, preceding+tc.line+"\n")
				got, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
				if !errors.Is(err, ErrClockoliJSONLCallback) || !got.Partial || got.Cursor.Offset != int64(len(preceding)) || len(got.Records) != 0 {
					t.Fatalf("alias accepted with prefix %t: %+v %v", preceding != "", got, err)
				}
			}
		})
	}
}
