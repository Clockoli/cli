package main

import (
	"bytes"
	"os"
	"testing"
)

func TestPinnedGeneration(t *testing.T) {
	for name, pin := range map[string]string{"codex.go": upstream, "clockoli_incremental_codex.go": local} {
		src, err := os.ReadFile("../../../pkg/ai/" + name)
		if err != nil {
			t.Fatal(err)
		}
		a, b := rewrite(bytes.Clone(src), pin), rewrite(bytes.Clone(src), pin)
		if !bytes.Equal(a, b) || bytes.Equal(a, src) {
			t.Fatal("overlay not reproducible")
		}
		if pin != upstream {
			continue
		}
		for _, tc := range []struct{ old, new string }{
			{"handleTranscriptLine", "processLine"},
			{"codexPayload struct", "changedPayload struct"},
			{"state.trackModel(logLine)\n\tg.backfillUserModel", "state.trackUserMessage(logLine)\n\tg.backfillUserModel"},
			{"turn_context", "context_v2"},
		} {
			changed := bytes.ReplaceAll(src, []byte(tc.old), []byte(tc.new))
			if bytes.Equal(src, changed) {
				t.Fatal("fixture did not mutate source")
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("accepted drift in %s", tc.old)
					}
				}()
				rewrite(changed, pin)
			}()
		}
	}
}
