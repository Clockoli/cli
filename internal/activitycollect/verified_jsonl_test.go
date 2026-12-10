//go:build darwin

package activitycollect

import (
	"context"
	"os"
	"testing"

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
