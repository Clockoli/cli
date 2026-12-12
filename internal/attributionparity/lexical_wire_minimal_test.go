package attributionparity

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGeneralLexicalWireClauseAndInlineReference(t *testing.T) {
	terms := words("Durable snapshot cursor reconciliation")
	chunks := []string{"Implement durable snapshot cursor reconciliation. Unrelated personal note FAKE_SENTINEL_CLAUSE", "Review durable snapshot cursor reconciliation at https://example.invalid/FAKE_SENTINEL_INLINE"}
	selected, partial := salientGeneral(chunks, terms, 420)
	wire, err := json.Marshal(selected)
	if err != nil {
		t.Fatal(err)
	}
	if !partial || len(selected) != 2 || !strings.Contains(string(wire), "Implement durable snapshot cursor reconciliation") || strings.Contains(string(wire), "FAKE_SENTINEL") {
		t.Fatal("relevant clause projection disclosed unrelated clause or inline reference")
	}
}

func TestGeneralExcerptSplitEvidenceAndGeneratedNotes(t *testing.T) {
	terms := words("Durable snapshot cursor")
	got, _ := salientGeneral([]string{"Review durable storage.", "Check the snapshot.", "context: Selection cursor PRIVATE", "Unrelated PRIVATE"}, terms, 420)
	if len(got) != 2 || strings.Contains(strings.Join(got, " "), "PRIVATE") {
		t.Fatalf("split request: %q", got)
	}
	for _, chunks := range [][]string{
		{"Review durable storage."},
		{"Inspect https://example.invalid/durable/snapshot/cursor"},
		{"## Code notes — durable snapshot cursor <!-- air-session-notes:v1 -->"},
		{"Review the snapshot cursor password=\"PRIVATE CREDENTIAL\"", "Review the snapshot cursor password=\"PRIVATE CREDENTIAL\""},
	} {
		got, _ := salientGeneral(chunks, terms, 420)
		if len(chunks) == 1 && len(got) != 0 || len(chunks) > 1 && (len(got) != 1 || strings.Contains(got[0], "PRIVATE")) {
			t.Fatalf("unsafe selection: %q", got)
		}
	}
}

func TestRussianPasswordProjection(t *testing.T) {
	s := "Review snapshot cursor пароль Fake_Value_42"
	got, _ := salientGeneral([]string{s}, words("snapshot cursor"), 420)
	if len(got) != 1 || strings.Contains(got[0], "Fake_Value") || strings.Contains(GeneralProviderDisplayTitle(s), "Fake_Value") {
		t.Fatal("password survived context or title projection")
	}
}
