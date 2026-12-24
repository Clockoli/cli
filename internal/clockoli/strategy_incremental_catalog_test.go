package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

func TestStrategyIncrementalCatalogLateManualTaskWithoutRepository(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(context.Background(), attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	scope := store.ScopedID("test-scope", "manual")
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", TaskKind: "manual", TaskID: "board:entry", Title: "Compile release notes", StartUTC: time.UnixMilli(1000).UTC(), EndUTC: time.UnixMilli(4000).UTC(), KnownMS: 2500}
	records, tasks, err := strategyIncrementalCatalog(store, scope, clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}})
	if err != nil || len(records) != 1 || len(tasks) != 1 {
		t.Fatalf("manual task omitted: %+v %+v %v", records, tasks, err)
	}
	before, err := d.PrepareChronological(nil, records, 0, 2000, 2000)
	if err != nil || len(before.Keys) != 0 {
		t.Fatalf("future task leaked into catalog: %+v %v", before.Keys, err)
	}
	after, err := d.PrepareChronological(nil, records, 0, 3000, 3000)
	if err != nil || len(after.Keys) != 1 {
		t.Fatalf("late task unavailable: %+v %v", after.Keys, err)
	}
}
