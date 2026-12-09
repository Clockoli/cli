//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestAttributionBatchOutbox(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	task := s.ScopedID("task", "shared-batch-offer")
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic"}, 0); err != nil {
		t.Fatal(err)
	}
	call := AttributionBatch{ID: s.ScopedID("invocation", "batch"), ContextID: s.ScopedID("batch-context", "source-scope-candidate-set"), ModelID: "model", PromptVersion: "v1", InputTokens: 101, OutputTokens: 23}
	for i := 0; i < 25; i++ {
		c := AttributionBatchCase{ID: s.ScopedID("case", fmt.Sprint(i))}
		for j := 0; j < 12; j++ {
			id := task
			if j > 0 {
				id = s.ScopedID("task", fmt.Sprint(j))
				if i == 0 {
					if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: id, Text: "synthetic"}, 0); err != nil {
						t.Fatal(err)
					}
				}
			}
			c.Offers = append(c.Offers, AttributionBatchOffer{TaskID: id, TaskRevision: 1, ChoiceID: s.ScopedID("choice", fmt.Sprint(i), fmt.Sprint(j))})
		}
		call.Cases = append(call.Cases, c)
	}
	if err := s.SaveAttributionBatch(ctx, call); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAttributionBatch(ctx, call); err != nil {
		t.Fatalf("exact replay: %v", err)
	}
	var usageRows, predictionRows int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM attribution_usage WHERE id=?`, call.ID).Scan(&usageRows); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM attribution_predictions WHERE invocation_id=?`, call.ID).Scan(&predictionRows); err != nil {
		t.Fatal(err)
	}
	if usageRows != 1 || predictionRows != 300 {
		t.Fatalf("batch rows: usage=%d predictions=%d", usageRows, predictionRows)
	}
	if n, err := s.AttributionUsageTotal(ctx); err != nil || n != 124 {
		t.Fatalf("one usage row: %d %v", n, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenExisting(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	query := call
	query.Cases = append([]AttributionBatchCase(nil), call.Cases...)
	for i := range query.Cases {
		query.Cases[i].Offers = append([]AttributionBatchOffer(nil), call.Cases[i].Offers...)
		for j := range query.Cases[i].Offers {
			query.Cases[i].Offers[j].ChoiceID = ""
		}
	}
	got, ok, err := s.ReadAttributionBatch(ctx, query)
	if err != nil || !ok || len(got.Cases) != 25 || got.Cases[24].Offers[0].ChoiceID != call.Cases[24].Offers[0].ChoiceID {
		t.Fatalf("restart read: %+v %v %v", got, ok, err)
	}
	for _, change := range []func(*AttributionBatch){
		func(v *AttributionBatch) { v.ContextID = s.ScopedID("batch-context", "changed") },
		func(v *AttributionBatch) { v.ModelID = "different" },
		func(v *AttributionBatch) { v.PromptVersion = "v2" },
		func(v *AttributionBatch) { v.Cases = v.Cases[:24] },
		func(v *AttributionBatch) {
			v.Cases = append([]AttributionBatchCase(nil), v.Cases...)
			v.Cases[0].Offers = v.Cases[0].Offers[:11]
		},
		func(v *AttributionBatch) {
			v.Cases = append([]AttributionBatchCase(nil), v.Cases...)
			v.Cases[0].ID = s.ScopedID("case", "different")
		},
	} {
		v := query
		change(&v)
		if _, _, err := s.ReadAttributionBatch(ctx, v); !errors.Is(err, ErrConflict) {
			t.Fatalf("changed lookup accepted: %v", err)
		}
	}
	changed := call
	changed.Cases = append([]AttributionBatchCase(nil), call.Cases...)
	changed.Cases[0].Offers = append([]AttributionBatchOffer(nil), call.Cases[0].Offers...)
	changed.Cases[0].Offers[0].ChoiceID = s.ScopedID("choice", "changed")
	if err := s.SaveAttributionBatch(ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed replay: %v", err)
	}
	changed.ContextID = s.ScopedID("batch-context", "changed")
	if err := s.SaveAttributionBatch(ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed batch context replay: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "changed"}, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadAttributionBatch(ctx, query); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale task revision: %v", err)
	}
}

func TestAttributionBatchRollbackAndValidation(t *testing.T) {
	s, _, _ := fixture(t)
	defer s.Close()
	ctx := context.Background()
	task := s.ScopedID("task", "valid")
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic"}, 0); err != nil {
		t.Fatal(err)
	}
	call := AttributionBatch{ID: s.ScopedID("invocation", "rollback"), ContextID: s.ScopedID("batch", "rollback"), ModelID: "model", PromptVersion: "v1", InputTokens: 3, Cases: []AttributionBatchCase{{ID: s.ScopedID("case", "one"), Offers: []AttributionBatchOffer{{TaskID: task, TaskRevision: 1, ChoiceID: task}, {TaskID: s.ScopedID("task", "missing"), TaskRevision: 1, ChoiceID: task}}}}}
	if err := s.SaveAttributionBatch(ctx, call); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing task: %v", err)
	}
	var usage, predictions int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM attribution_usage WHERE id=?`, call.ID).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM attribution_predictions WHERE invocation_id=?`, call.ID).Scan(&predictions); err != nil {
		t.Fatal(err)
	}
	if usage != 0 || predictions != 0 {
		t.Fatalf("partial insert: %d %d", usage, predictions)
	}
	call.Cases[0].Offers[1].TaskID = task
	if err := s.SaveAttributionBatch(ctx, call); err == nil {
		t.Fatal("duplicate task offer accepted")
	}
	call.Cases[0].Offers = call.Cases[0].Offers[:1]
	call.Cases = append(call.Cases, call.Cases[0])
	if err := s.SaveAttributionBatch(ctx, call); err == nil {
		t.Fatal("duplicate case accepted")
	}
	call.Cases = call.Cases[:1]
	call.Cases[0].Offers[0].ChoiceID = "raw text"
	if err := s.SaveAttributionBatch(ctx, call); err == nil {
		t.Fatal("raw choice accepted")
	}
	call.Cases[0].Offers[0].ChoiceID = task
	if err := s.SaveAttributionBatch(ctx, call); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM attribution_predictions WHERE invocation_id=?`, call.ID); err != nil {
		t.Fatal(err)
	}
	query := call
	query.Cases = []AttributionBatchCase{{ID: call.Cases[0].ID, Offers: []AttributionBatchOffer{{TaskID: task, TaskRevision: 1}}}}
	if _, _, err := s.ReadAttributionBatch(ctx, query); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial read: %v", err)
	}
	if err := s.SaveAttributionBatch(ctx, call); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial replay: %v", err)
	}
}
