//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"errors"
	"testing"
)

func TestStreamLocalHermesSnapshotSessionCallbackFailureAndCancellation(t *testing.T) {
	_, path := hermesPageTestDB(t, "CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions (id TEXT PRIMARY KEY, input_tokens INTEGER)", "INSERT INTO sessions VALUES ('a',NULL)")
	sentinel := errors.New("session callback failure")
	err := StreamLocalHermesSnapshot(context.Background(), path, nil, func(page []LocalHermesSessionRow) error {
		if len(page) != 1 || page[0].ID != "a" || page[0].InputTokens.Valid {
			t.Fatalf("nullable usage: %+v", page)
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("session callback error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	emitted := false
	err = StreamLocalHermesSnapshot(ctx, path, func([]LocalHermesRow) error { emitted = true; return nil }, func([]LocalHermesSessionRow) error { emitted = true; return nil })
	if !errors.Is(err, context.Canceled) || emitted {
		t.Fatalf("cancellation = %v emitted=%t", err, emitted)
	}
}
