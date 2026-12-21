package activitycollect

import (
	"context"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesReconcileMissingPreservesRowsAndRecovers(t *testing.T) {
	s, db, source, _ := hermesFixture(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`); err != nil {
		t.Fatal(err)
	}
	hermesInsert(t, db, 1, "private-session", "copy")
	if out, err := CollectHermes(ctx, s, source); err != nil || out.Status != "complete" {
		t.Fatalf("initial snapshot: %+v %v", out, err)
	}
	before := hermesCursor(t, s, source)
	if out, err := ReconcileMissing(ctx, s, "hermes", []ai.LocalActivitySource{source}); err != nil || out.Missing != 0 {
		t.Fatalf("present source: %+v %v", out, err)
	}
	if out, err := ReconcileMissing(ctx, s, "hermes", nil); err != nil || out.Missing != 1 {
		t.Fatalf("first missing transition: %+v %v", out, err)
	}
	missing := hermesCursor(t, s, source)
	if missing.Status != "missing" || missing.Generation != before.Generation || missing.Offset != before.Offset || missing.Fingerprint != before.Fingerprint || missing.SourceIdentity != before.SourceIdentity {
		t.Fatalf("missing discarded durable cursor: %+v", missing)
	}
	if got := summary(t, s); got.Observations != 1 || !got.Partial {
		t.Fatalf("missing discarded published metadata: %+v", got)
	}
	if out, err := ReconcileMissing(ctx, s, "hermes", nil); err != nil || out.Missing != 0 {
		t.Fatalf("repeated missing transition: %+v %v", out, err)
	}
	if out, err := CollectHermes(ctx, s, source); err != nil || out.Status != "complete" {
		t.Fatalf("reappearing source: %+v %v", out, err)
	}
	if got := summary(t, s); got.Observations != 1 || !got.Complete {
		t.Fatalf("reappearing source duplicated evidence: %+v", got)
	}
	if _, err := ReconcileMissing(ctx, s, "hermes", []ai.LocalActivitySource{{Harness: "hermes", Type: "jsonl", Path: source.Path}}); err == nil {
		t.Fatal("accepted a mismatched discovered source type")
	}
}
