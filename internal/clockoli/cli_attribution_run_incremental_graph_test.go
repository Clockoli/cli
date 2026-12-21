package clockoli

import (
	"context"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	"os"
	"path/filepath"
	"testing"
)

func TestIncrementalGraphRevisesOnlyRelatedTask(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	graph := filepath.Join(root, "graph.json")
	if err := os.WriteFile(graph, []byte(`{"nodes":[],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(context.Background(), attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	c := AttributionRunPreparation{Graph: graph, Destination: "local:fixture", StorageLogin: "tester", ActorKind: "human", ActorID: "github:123"}
	a, b := "https://github.com/acme/foo/issues/123", "https://github.com/acme/foo/issues/124"
	snapshot := clockolitime.AttributionSnapshot{Records: []clockolitime.Record{{URL: a, TaskKind: "github_issue", TaskID: "url:" + a, Title: "first"}, {URL: b, TaskKind: "github_issue", TaskID: "url:" + b, Title: "second"}}}
	if err := runPreparationTasks(context.Background(), store, c, snapshot); err != nil {
		t.Fatal(err)
	}
	scope := store.ScopedID("clockoli-time-scope", c.Destination, c.StorageLogin, c.ActorKind, c.ActorID)
	ids := []string{store.ScopedID("clockoli-time-task", scope, "github_issue", "url:"+a), store.ScopedID("clockoli-time-task", scope, "github_issue", "url:"+b)}
	before := []int64{}
	for _, id := range ids {
		rev, _, e := store.AttributionTaskRevision(context.Background(), id)
		if e != nil {
			t.Fatal(e)
		}
		before = append(before, rev)
	}
	if err := os.WriteFile(graph, []byte(`{"nodes":[{"url":"https://github.com/acme/foo/issues/123","body_excerpt":"new related details"}],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runPreparationTasks(context.Background(), store, c, snapshot); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		rev, _, e := store.AttributionTaskRevision(context.Background(), id)
		if e != nil {
			t.Fatal(e)
		}
		want := before[i]
		if i == 0 {
			want++
		}
		if rev != want {
			t.Fatalf("task %d revision=%d, want %d", i, rev, want)
		}
	}
	// Change edges only: node metadata stays identical. Both endpoints must
	// revise, and no unrelated task metadata is invented.
	if err := os.WriteFile(graph, []byte(`{"nodes":[{"url":"https://github.com/acme/foo/issues/123","body_excerpt":"new related details"}],"edges":[{"from":"https://github.com/acme/foo/issues/123","to":"https://github.com/acme/foo/issues/124","kind":"related","first_known_at":"2026-08-01T00:00:00Z"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runPreparationTasks(context.Background(), store, c, snapshot); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		rev, _, e := store.AttributionTaskRevision(context.Background(), id)
		want := before[i] + 1
		if i == 0 {
			want++
		}
		if e != nil || rev != want {
			t.Fatalf("edge-only task %d revision=%d want=%d err=%v", i, rev, want, e)
		}
	}
}
