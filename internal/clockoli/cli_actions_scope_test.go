package clockoli

import (
	"context"
	"testing"
)

func TestActionsUnknownStorageScope(t *testing.T) {
	for _, scope := range []string{"", "github:17:private", "github:/bad", "file:sample/archive"} {
		if githubRunLookup(context.Background(), "tester", scope) != nil {
			t.Fatal("unresolved storage must not enable lookup")
		}
	}
	run := githubRunLookup(context.Background(), "", "github:harbor/ledger:local")
	if run == nil || run("https://github.com/Harbor/Ledger/actions/runs/6", "https://github.com/harbor/ledger/pull/5") != "" {
		t.Fatal("storage run accepted")
	}
}
