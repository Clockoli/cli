//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"testing"
)

func TestOrdinaryHermesUnverifiedRootUIDDoesNotHideVerifiedSteer(t *testing.T) {
	db, path := hermesTextFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions VALUES ('root','cli','cli',NULL,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages VALUES (1,'root','user',1,'Unverified background task',NULL,'same',0)`); err != nil {
		t.Fatal(err)
	}
	steer := hermesSteerPrefix + "Review task" + hermesSteerSuffix
	if _, err := db.Exec(`INSERT INTO messages VALUES (2,'root','user',2,?,'steer','same',0)`, steer); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadLocalHermesDirectText(context.Background(), path, "task")
	if err != nil || len(rows) != 2 {
		t.Fatalf("ordinary native read: rows=%d err=%v", len(rows), err)
	}
	if rows[0].IndependentHuman || !rows[1].IndependentHuman || rows[1].Classification != "direct" || rows[1].Snippet == "" {
		t.Fatalf("unverified root UID hid a verified steer: first=%s second=%s", rows[0].Classification, rows[1].Classification)
	}
}
