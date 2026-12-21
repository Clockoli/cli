//go:build darwin

package activitycollect

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestVerifiedJSONLUnchangedAndHistoricalRewrite(t *testing.T) {
	s, _, source := fixture(t)
	appendLines(t, source.Path, meta, started, complete)
	if got, err := Collect(context.Background(), s, source); err != nil || got.Status != "complete" {
		t.Fatalf("initial collection: %+v %v", got, err)
	}
	calls := 0
	reader := func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		calls++
		return ai.ReadLocalCodexSource(ctx, source, cursor)
	}
	got, err := collectVerifiedJSONL(context.Background(), s, source, reader)
	if err != nil || got.Status != "complete" || calls != 0 {
		t.Fatalf("unchanged source reparsed: %+v %v reader calls %d", got, err, calls)
	}
	stat, err := os.Stat(source.Path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(source.Path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteAt([]byte("X"), 0); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(source.Path, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	_, _ = collectVerifiedJSONL(context.Background(), s, source, reader)
	if calls == 0 {
		t.Fatal("same-size historical rewrite with restored mtime skipped")
	}
}

func TestVerifiedJSONLAppendAndRestart(t *testing.T) {
	s, _, source := fixture(t)
	appendLines(t, source.Path, meta, started)
	if _, err := Collect(context.Background(), s, source); err != nil {
		t.Fatal(err)
	}
	appendLines(t, source.Path, complete)
	got, err := Collect(context.Background(), s, source)
	if err != nil || got.Status != "complete" || got.Observations != 1 {
		t.Fatalf("new appended record not collected: %+v %v", got, err)
	}
	id, err := s.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		t.Fatal(err)
	}
	cursor, _, err := s.Cursor(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Offset != cursor.SourceSize {
		t.Fatal("incomplete appended cursor")
	}
	calls := 0
	got, err = collectVerifiedJSONL(context.Background(), s, source, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		calls++
		return ai.ReadLocalCodexSource(ctx, source, cursor)
	})
	if err != nil || got.Status != "complete" || calls != 0 {
		t.Fatalf("unchanged after append: %+v %v reader calls %d", got, err, calls)
	}
}

func TestWindowedCollectionAuthenticatesUnchangedJSONL(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started, complete)
	ctx := context.Background()
	if _, e := CollectDateRange(ctx, s, src, time.Unix(0, 0).UTC(), time.Now().UTC().AddDate(10, 0, 0)); e != nil {
		t.Fatal(e)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	c, ok, e := s.Cursor(ctx, id)
	if e != nil || !ok {
		t.Fatal(e)
	}
	if valid, e := VerifiedJSONLSource(ctx, s, src, c); e != nil || !valid {
		t.Fatalf("normal sync lost its cursor proof: %v", e)
	}
	appendLines(t, src.Path, complete)
	if valid, _ := VerifiedJSONLSource(ctx, s, src, c); valid {
		t.Fatal("append used stale proof")
	}
}
