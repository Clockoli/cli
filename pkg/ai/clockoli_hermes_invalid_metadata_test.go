//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"errors"

	"strings"
	"testing"
)

func TestLocalHermesSourceMetadataErrorIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, messageSchema, sessionSchema, insert string
	}{
		{"negative counter", "CREATE TABLE messages(id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions(id TEXT PRIMARY KEY,input_tokens INTEGER)", "INSERT INTO sessions VALUES('private-session',-1)"},
		{"invalid timestamp", "CREATE TABLE messages(id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions(id TEXT PRIMARY KEY)", "INSERT INTO messages VALUES(1,'private-session','user','bad timestamp')"},
		{"oversized metadata", "CREATE TABLE messages(id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions(id TEXT PRIMARY KEY)", "INSERT INTO messages VALUES(1,'private-session','user',1795626000)"},
		{"missing message column", "CREATE TABLE messages(id INTEGER PRIMARY KEY, session_id TEXT, role TEXT)", "CREATE TABLE sessions(id TEXT PRIMARY KEY)", ""},
		{"missing session column", "CREATE TABLE messages(id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions(other TEXT)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, path := hermesPageTestDB(t, tc.messageSchema, tc.sessionSchema)
			if tc.insert != "" {
				if _, err := db.Exec(tc.insert); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "oversized metadata" {
				if _, err := db.Exec("UPDATE messages SET session_id=?", strings.Repeat("private", 10000)); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			switch tc.name {
			case "negative counter", "missing session column":
				_, _, _, _, err = ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
			default:
				_, _, _, _, err = ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 1)
			}
			if !errors.Is(err, ErrLocalHermesInvalidMetadata) || strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "private") {
				t.Fatalf("page identity/leak: %v", err)
			}
			err = StreamLocalHermesSnapshot(context.Background(), path, nil, nil)
			if !errors.Is(err, ErrLocalHermesInvalidMetadata) || strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "private") {
				t.Fatalf("snapshot identity/leak: %v", err)
			}
		})
	}
}

func TestLocalHermesNonDataErrorIdentity(t *testing.T) {
	_, path := hermesPageTestDB(t,
		"CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,timestamp REAL)",
		"CREATE TABLE sessions(id TEXT PRIMARY KEY)",
		"INSERT INTO messages VALUES(1,'s','user',1795626000)")
	callbackErr := errors.New("callback failure")
	err := StreamLocalHermesSnapshot(context.Background(), path, func([]LocalHermesRow) error { return callbackErr }, nil)
	if !errors.Is(err, callbackErr) || errors.Is(err, ErrLocalHermesInvalidMetadata) {
		t.Fatalf("callback identity: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _, _, err = ReadLocalHermesMessagePage(ctx, path, 0, 0, 1)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrLocalHermesInvalidMetadata) {
		t.Fatalf("context identity: %v", err)
	}
	_, _, _, _, err = ReadLocalHermesMessagePage(context.Background(), path+"/missing", 0, 0, 1)
	if err == nil || errors.Is(err, ErrLocalHermesInvalidMetadata) {
		t.Fatalf("I/O identity: %v", err)
	}

}
