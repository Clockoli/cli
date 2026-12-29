//go:build netbsd || dragonfly || (freebsd && !(amd64 || arm64)) || (openbsd && !(amd64 || arm64))

package ai

import (
	"context"
	"testing"
)

func TestUnsupportedOpenCodeSQLiteFailsClosed(t *testing.T) {
	const privatePath = "/private/opencode.db"
	sources, err := LocalOpenCodeSQLiteSources(context.Background())
	if sources != nil || err == nil || err.Error() != "OpenCode SQLite source discovery unsupported on this platform" {
		t.Fatalf("unsupported discovery: %+v %v", sources, err)
	}
	read, err := ReadLocalOpenCodeSQLite(context.Background(), LocalActivitySource{Harness: "opencode", Type: "sqlite", Path: privatePath})
	if err == nil || err.Error() != "OpenCode SQLite reader unsupported on this platform" || read.Reset || read.Partial || len(read.Records) != 0 || read.Cursor != (ClockoliJSONLCursor{}) {
		t.Fatalf("unsupported read: %+v %v", read, err)
	}
	files, err := LocalOpenCodeFileSources(context.Background())
	if files != nil || err == nil || err.Error() != "OpenCode root discovery failed" {
		t.Fatalf("unsupported file discovery: %+v %v", files, err)
	}
}
