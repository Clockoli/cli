//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestIndexedPublicationRequiresCompleteEOFAndKeepsOldIndex(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	b := batch(id)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	complete, _, _ := s.Cursor(ctx, id)
	old := IndexedActivity{ID: s.ScopedID("index", "published"), Text: "published token"}
	if err := s.ReplaceIndexedActivities(ctx, id, complete, []IndexedActivity{old}); err != nil {
		t.Fatal(err)
	}
	partial := b
	partial.Expected = &complete
	partial.Source.Status = "partial"
	partial.Source.Offset++
	partial.Source.SourceSize += 2
	partial.Outcome.Status = "partial"
	if err := s.Apply(ctx, partial); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{{ID: s.ScopedID("index", "partial"), Text: "partial token"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial index publication: %v", err)
	}
	if got, err := s.ListActivities(ctx, 10); err != nil || len(got) != 0 {
		t.Fatalf("partial source exposed index: %v %v", got, err)
	}
	partial.Source.Offset = partial.Source.SourceSize
	partial.Expected = &cursor
	if err := s.Apply(ctx, partial); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ = s.Cursor(ctx, id)
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial-at-EOF index publication: %v", err)
	}
	if err := s.ReplaceIndexedActivities(ctx, id, complete, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale index CAS: %v", err)
	}
}

func TestSegmentPublicationRequiresHalfOpenEvidenceAndTimeBounds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stamp int64
	}{{"segment end", 1500}, {"segment and time end", 2000}} {
		t.Run(tc.name, func(t *testing.T) {
			s, id, cursor, seg, _, _ := publicationFixture(t)
			ctx := context.Background()
			if tc.stamp != 1500 {
				b := batch(id)
				b.Expected = &cursor
				b.Observations[0].TimestampMS = tc.stamp
				if err := s.Apply(ctx, b); err != nil {
					t.Fatal(err)
				}
				var ok bool
				var err error
				cursor, ok, err = s.Cursor(ctx, id)
				if err != nil || !ok {
					t.Fatalf("updated source cursor unavailable: %v", err)
				}
			}
			seg.ID = s.ScopedID("segment", tc.name)
			seg.StartMS, seg.EndMS = tc.stamp-1, tc.stamp
			if err := s.ReplaceAttributionSegments(ctx, id, cursor, []AttributionSegment{seg}); !errors.Is(err, ErrConflict) {
				t.Fatalf("exclusive end observation accepted: %v", err)
			}
			seg.StartMS = tc.stamp
			if err := s.ReplaceAttributionSegments(ctx, id, cursor, []AttributionSegment{seg}); err == nil {
				t.Fatal("empty half-open segment accepted")
			}
		})
	}
	s, id, cursor, seg, _, _ := publicationFixture(t)
	seg.StartMS, seg.EndMS = 1500, 1501
	if err := s.ReplaceAttributionSegments(context.Background(), id, cursor, []AttributionSegment{seg}); err != nil {
		t.Fatalf("inclusive start observation was rejected: %v", err)
	}
}

func publicationFixture(t *testing.T) (*Store, string, CursorState, AttributionSegment, TimeImportScope, clockolitime.Record) {
	t.Helper()
	s, _, id := fixture(t)
	ctx := context.Background()
	b := batch(id)
	b.Observations[0].TimestampMS = 1500
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	scope := importScope()
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 1000, 2000)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	scopeID := s.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	taskID := s.keyedEntry(scopeID, record).task
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: taskID, Text: "synthetic task"}, 0); err != nil {
		t.Fatal(err)
	}
	seg := AttributionSegment{ID: s.ScopedID("segment", "published"), SourceID: id, StartMS: 1400, EndMS: 1600, TaskID: taskID, TaskRevision: 1}
	if err := s.ReplaceAttributionSegments(ctx, id, cursor, []AttributionSegment{seg}); err != nil {
		t.Fatal(err)
	}
	return s, id, cursor, seg, scope, record
}

func TestStagePromotionInvalidatesSourceSegmentsAndQueues(t *testing.T) {
	s, id, cursor, seg, _, _ := publicationFixture(t)
	ctx := context.Background()
	before, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	b := batch(id)
	b.Source.Generation++
	b.Observations[0].TimestampMS = 1500
	b.Observations[0].ID = s.ScopedID("observation", "staged-native")
	b.Usage[0].ID = s.ScopedID("usage", "staged-native")
	if err := s.RestartStage(ctx, StageBatch{Base: cursor, Batch: b, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, ok, err := s.Stage(ctx, id)
	if err != nil || !ok {
		t.Fatalf("stage unavailable: %v", err)
	}
	if err := s.PromoteStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListAttributionSegments(ctx, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("staged evidence retained old segment: %+v %v", got, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM attribution_segments WHERE id=?`, seg.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("staged evidence retained physical segment: %d %v", n, err)
	}
	after, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(after) <= len(before) {
		t.Fatalf("staged evidence omitted invalidation: %+v %v", after, err)
	}
}

func TestCursorChangeQueuesEvidenceAfterSegmentInvalidation(t *testing.T) {
	s, id, cursor, _, _, _ := publicationFixture(t)
	ctx := context.Background()
	before, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	b := batch(id)
	b.Expected = &cursor
	b.Observations[0].TimestampMS = 1500
	b.Source.Offset++
	b.Source.SourceSize++
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListAttributionSegments(ctx, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("cursor changed but segment retained: %+v %v", got, err)
	}
	after, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(after) <= len(before) {
		t.Fatalf("cursor invalidation omitted matching time range: %+v %v", after, err)
	}
}

func TestSameCursorIdenticalEvidenceKeepsSegmentsAndQueue(t *testing.T) {
	s, id, cursor, seg, _, _ := publicationFixture(t)
	ctx := context.Background()
	before, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	b := batch(id)
	b.Expected = &cursor
	b.Observations[0].TimestampMS = 1500
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListAttributionSegments(ctx, 10)
	if err != nil || len(got) != 1 || got[0].ID != seg.ID {
		t.Fatalf("identical native evidence invalidated segment: %+v %v", got, err)
	}
	after, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(after) != len(before) {
		t.Fatalf("identical native evidence queued work: %+v %v", after, err)
	}
}

func TestSameCursorObservationReparentInvalidatesSegmentsAndQueues(t *testing.T) {
	s, id, cursor, seg, _, _ := publicationFixture(t)
	ctx := context.Background()
	b := batch(id)
	b.Expected = &cursor
	b.Observations[0].TimestampMS = 1500
	newSession := s.ScopedID("session", "other")
	b.Sessions = append(b.Sessions, Session{ID: newSession})
	b.Observations[0].SessionID = newSession
	b.Observations[0].TurnID = ""
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListAttributionSegments(ctx, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("same cursor reparent retained segments: %v %v", got, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM attribution_segments WHERE id=?`, seg.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale segment row: %d %v", n, err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) < 2 {
		t.Fatalf("reparent invalidation: %v %v", queue, err)
	}
}

func TestSameCursorObservationKindAndRoleChangesInvalidateDerivedRows(t *testing.T) {
	for _, field := range []string{"kind", "role"} {
		t.Run(field, func(t *testing.T) {
			s, id, cursor, _, _, _ := publicationFixture(t)
			ctx := context.Background()
			indexed := IndexedActivity{ID: s.ScopedID("index", field), Text: "synthetic token"}
			if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{indexed}); err != nil {
				t.Fatal(err)
			}
			before, err := s.ListTimeInvalidations(ctx, 10)
			if err != nil {
				t.Fatal(err)
			}
			b := batch(id)
			b.Expected = &cursor
			b.Observations[0].TimestampMS = 1500
			if field == "kind" {
				b.Observations[0].Kind = "tool_call"
			} else {
				b.Observations[0].Role = "user"
			}
			if err := s.Apply(ctx, b); err != nil {
				t.Fatal(err)
			}
			if got, err := s.ListAttributionSegments(ctx, 10); err != nil || len(got) != 0 {
				t.Fatalf("changed %s kept segment: %v %v", field, got, err)
			}
			if got, err := s.ListActivities(ctx, 10); err != nil || len(got) != 0 {
				t.Fatalf("changed %s kept index: %v %v", field, got, err)
			}
			after, err := s.ListTimeInvalidations(ctx, 10)
			if err != nil || len(after) <= len(before) {
				t.Fatalf("changed %s omitted invalidation: %v %v", field, after, err)
			}
		})
	}
}

func TestPublicationInvalidationQueueFailureRollsBack(t *testing.T) {
	for _, kind := range []string{"source", "time"} {
		t.Run(kind, func(t *testing.T) {
			s, id, cursor, seg, scope, record := publicationFixture(t)
			ctx := context.Background()
			if _, err := s.db.Exec(`CREATE TRIGGER reject_queue BEFORE INSERT ON time_invalidations BEGIN SELECT RAISE(FAIL,'synthetic queue failure'); END`); err != nil {
				t.Fatal(err)
			}
			if kind == "source" {
				b := batch(id)
				b.Expected = &cursor
				b.Observations[0].TimestampMS = 1600
				if err := s.Apply(ctx, b); err == nil {
					t.Fatal("source publication escaped failed queue")
				}
			} else {
				if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete)); err == nil {
					t.Fatal("time deletion escaped failed queue")
				}
			}
			got, err := s.ListAttributionSegments(ctx, 10)
			if err != nil || len(got) != 1 || got[0].ID != seg.ID {
				t.Fatalf("failed publication removed segment: %+v %v", got, err)
			}
			if current, _, err := s.Cursor(ctx, id); err != nil || current != cursor {
				t.Fatalf("failed publication changed cursor: %+v %v", current, err)
			}
			if kind == "time" {
				scopeID := s.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
				var n int
				if err := s.db.QueryRow(`SELECT count(*) FROM time_entries WHERE id=?`, s.keyedEntry(scopeID, record).id).Scan(&n); err != nil || n != 1 {
					t.Fatalf("failed deletion removed native entry: %d %v", n, err)
				}
			}
		})
	}
}

func TestTimeImportEditAndDeleteInvalidatePublishedSegments(t *testing.T) {
	for _, kind := range []string{"edit", "delete", "reparent"} {
		t.Run(kind, func(t *testing.T) {
			s, id, cursor, seg, scope, record := publicationFixture(t)
			ctx := context.Background()
			var records []clockolitime.Record
			switch kind {
			case "edit":
				record.StartUTC = record.StartUTC.Add(3e9)
				record.EndUTC = record.EndUTC.Add(3e9)
				records = []clockolitime.Record{record}
			case "reparent":
				record.TaskID = "url:https://github.com/org/repo/issues/2"
				record.URL = "https://github.com/org/repo/issues/2"
				records = []clockolitime.Record{record}
			}
			if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, records...)); err != nil {
				t.Fatal(err)
			}
			if got, err := s.ListAttributionSegments(ctx, 10); err != nil || len(got) != 0 {
				t.Fatalf("%s retained segment: %v %v", kind, got, err)
			}
			var n int
			if err := s.db.QueryRow(`SELECT count(*) FROM attribution_segments WHERE id=?`, seg.ID).Scan(&n); err != nil || n != 0 {
				t.Fatalf("%s retained physical segment: %d %v", kind, n, err)
			}
			if got, _, err := s.Cursor(ctx, id); err != nil || got != cursor {
				t.Fatalf("source identity changed: %+v %v", got, err)
			}
			queue, err := s.ListTimeInvalidations(ctx, 10)
			if err != nil || len(queue) < 2 {
				t.Fatalf("%s queue: %v %v", kind, queue, err)
			}
		})
	}
}

func TestTimeChangePreservesSegmentAtAdjacentHalfOpenBoundary(t *testing.T) {
	for _, operation := range []string{"delete", "edit"} {
		t.Run(operation, func(t *testing.T) {
			s, id, cursor, seg, scope, first := publicationFixture(t)
			ctx := context.Background()
			second := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1ME", first.URL, 2000, 3000)
			if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, first, second)); err != nil {
				t.Fatal(err)
			}
			b := batch(id)
			b.Expected = &cursor
			b.Observations[0].TimestampMS = 2050
			if err := s.Apply(ctx, b); err != nil {
				t.Fatal(err)
			}
			seg.StartMS, seg.EndMS = 2000, 2100
			if err := s.ReplaceAttributionSegments(ctx, id, cursor, []AttributionSegment{seg}); err != nil {
				t.Fatal(err)
			}
			records := []clockolitime.Record{second}
			if operation == "edit" {
				first.EndUTC = first.EndUTC.Add(-100 * time.Millisecond)
				records = append(records, first)
			}
			if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, records...)); err != nil {
				t.Fatal(err)
			}
			if got, err := s.ListAttributionSegments(ctx, 10); err != nil || len(got) != 1 || got[0].ID != seg.ID {
				t.Fatalf("%s of adjacent prior interval removed segment: %v %v", operation, got, err)
			}
		})
	}
}
