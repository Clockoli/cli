//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"testing"
)

func TestHermesPhysicalProbeDetectsWALInPlaceEdit(t *testing.T) {
	db, path := hermesPageTestDB(t, `CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,timestamp REAL)`, `CREATE TABLE sessions(id TEXT PRIMARY KEY)`, `INSERT INTO messages VALUES(1,'s','user',1795626000)`)
	db.Exec(`PRAGMA journal_mode=WAL`)
	db.Exec(`PRAGMA wal_autocheckpoint=0`)
	var info LocalHermesSnapshotInfo
	if err := StreamLocalHermesSnapshotWithInfo(context.Background(), path, func(i LocalHermesSnapshotInfo) error { info = i; return nil }, nil, nil); err != nil {
		t.Fatal(err)
	}
	if info.PhysicalStamp == "" {
		t.Fatal("missing physical stamp")
	}
	same, err := ProbeLocalHermesPhysicalSnapshot(context.Background(), path)
	if err != nil || same != info.PhysicalStamp {
		t.Fatalf("unchanged: %s %v", same, err)
	}
	if _, err = db.Exec(`UPDATE messages SET role='tool' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	same, err = ProbeLocalHermesPhysicalSnapshot(context.Background(), path)
	if err != nil || same == info.PhysicalStamp {
		t.Fatalf("WAL edit: %s %v", same, err)
	}
}
