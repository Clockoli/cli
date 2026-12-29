package ai

import (
	"context"
	"testing"
)

func TestCodexEvidenceNativeAssociationAcrossCursorRestart(t *testing.T) {
	source := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"s"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"t"}}`,
		`{"type":"response_item","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"synthetic request"}]}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"task_complete","turn_id":"t"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:04Z","payload":{"type":"user_message","message":"synthetic next request"}}`)
	first, err := readLocalCodexSourceWithReaderAndBudget(context.Background(), source, ClockoliJSONLCursor{}, ReadClockoliJSONLSource, clockoliJSONLBudget{Records: 2, Bytes: 1024})
	if err == nil || len(first.Records) != 2 {
		t.Fatal("expected bounded prefix")
	}
	second, err := ReadLocalCodexSource(context.Background(), source, first.Cursor)
	if err != nil || len(second.Records) != 2 {
		t.Fatal("cursor continuation failed", err)
	}
	got := CodexAttributionEvidence("source-A", append(first.Records, second.Records...))
	if len(got) != 4 || got[1].TurnID != "t" || got[1].Status != "complete" || got[3].TurnID != "" || got[3].Status != "unresolved" || got[1].SourceID != "source-A" {
		t.Fatal("native evidence association failed")
	}
}

func TestHermesEvidenceMissingAnchorsRemainExcludedOrUnresolved(t *testing.T) {
	rows := []LocalHermesRow{{ID: 1, SessionID: "child", Role: "user", MessageUID: "copy"}, {ID: 2, SessionID: "parent", Role: "user", MessageUID: "copy"}, {ID: 3, SessionID: "parent", Role: "user"}, {ID: 4, SessionID: "parent", Role: "user"}}
	got := HermesAttributionEvidence("db-A", rows, map[string]string{"child": "parent"}, map[string]string{"1": "delegated", "2": "direct", "3": "relay"})
	if len(got) != 4 || got[0].IndependentHuman || got[0].Classification != "delegated" || got[1].Classification != "direct" || !got[1].IndependentHuman || got[2].IndependentHuman || got[3].Classification != "unresolved" {
		t.Fatal("missing-anchor evidence promoted or fabricated")
	}
	// The second missing B2 anchor was filtered before this reader. No row in
	// this source can establish its provenance or recover it.
	for _, e := range got {
		if e.ID == "B2-upstream-excluded" {
			t.Fatal("invented excluded source ID")
		}
	}
}
