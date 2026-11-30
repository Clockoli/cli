package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openCodeFileFixture(t *testing.T, body string) LocalActivitySource {
	t.Helper()
	path := filepath.Join(t.TempDir(), "msg_test.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return LocalActivitySource{Harness: "opencode", Type: "json", Path: path}
}

func TestLocalOpenCodeMessageSnapshotsAndPrivacy(t *testing.T) {
	ctx := context.Background()
	secret := "private-prompt-secret"
	source := openCodeFileFixture(t, `{"id":"msg_test","sessionID":"ses_test","role":"assistant","time":{"created":1795600000000},"tokens":{"input":10,"output":4,"reasoning":2,"cache":{"read":3,"write":5}},"parts":[{"text":"`+secret+`"}],"path":{"cwd":"/private/cwd"}}`)
	first, err := ReadLocalOpenCodeFile(ctx, source, ClockoliJSONLCursor{})
	if err != nil || first.Partial || first.Reset || len(first.Records) != 1 {
		t.Fatalf("first: %+v %v", first, err)
	}
	rec := first.Records[0]
	if rec.Kind != "message" || rec.Role != "assistant" || rec.NativeKey != "msg_test" || rec.SessionID != "ses_test" || rec.TurnID != "" || rec.Offset != 0 || rec.Timestamp.IsZero() {
		t.Fatal("message identity or fabricated turn")
	}
	u := rec.Usage
	if u == nil || u.Semantics != "delta" || u.Input == nil || *u.Input != 10 || u.CacheWrite == nil || *u.CacheWrite != 5 || u.CachedInput == nil || *u.CachedInput != 3 || u.Output == nil || *u.Output != 4 || u.Reasoning == nil || *u.Reasoning != 2 {
		t.Fatal("usage snapshot")
	}
	if len(first.Cursor.SourceID) != 64 || first.Cursor.Offset <= 0 || first.Cursor.SourceSize != first.Cursor.Offset {
		t.Fatal("invalid file cursor")
	}
	encoded, _ := json.Marshal(struct {
		Source LocalActivitySource
		Read   LocalActivityRead
	}{source, first})
	for _, value := range []string{secret, source.Path, "/private/cwd", "parts"} {
		if strings.Contains(string(encoded), value) {
			t.Fatalf("private value leaked: %s", value)
		}
	}
	again, err := ReadLocalOpenCodeFile(ctx, source, first.Cursor)
	if err != nil || again.Partial || again.Reset || len(again.Records) != 0 || again.Cursor != first.Cursor {
		t.Fatal("unchanged file replay")
	}
	updated := `{"id":"msg_test","sessionID":"ses_test","role":"assistant","time":{"created":1795600000000},"tokens":{"output":9}}`
	if err := os.WriteFile(source.Path, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	later, err := ReadLocalOpenCodeFile(ctx, source, first.Cursor)
	if err != nil || !later.Reset || len(later.Records) != 1 || later.Records[0].NativeKey != rec.NativeKey || later.Records[0].Usage.Output == nil || *later.Records[0].Usage.Output != 9 || later.Records[0].Usage.Input != nil {
		t.Fatal("late usage was not a replacement snapshot")
	}
}

func TestLocalOpenCodeFileReplacementFailureAndRole(t *testing.T) {
	ctx := context.Background()
	body := `{"id":"msg_test","sessionID":"ses_test","role":"user","time":{"created":1795600000000}}`
	source := openCodeFileFixture(t, body)
	initial, err := ReadLocalOpenCodeFile(ctx, source, ClockoliJSONLCursor{})
	if err != nil || len(initial.Records) != 1 || initial.Records[0].Usage != nil || initial.Records[0].TurnID != "" {
		t.Fatal("user role")
	}
	replacement := strings.Replace(body, "user", "tool", 1)
	// Same-length, identical-content atomic replacement must still reset by OS identity.
	replacement = body
	temp := source.Path + ".new"
	if err := os.WriteFile(temp, []byte(replacement), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temp, source.Path); err != nil {
		t.Fatal(err)
	}
	next, err := ReadLocalOpenCodeFile(ctx, source, initial.Cursor)
	if err != nil || !next.Reset || len(next.Records) != 1 || next.Cursor.SourceID == initial.Cursor.SourceID {
		t.Fatal("same-byte atomic replacement not detected")
	}
	for _, bad := range []string{"{", `{"id":"msg_other","sessionID":"ses_test","role":"user","time":{"created":1795600000000}}`, `{"id":"msg_test","sessionID":"ses_test","role":"assistant","time":{"created":1795600000000},"tokens":{"input":-1}}`} {
		if err := os.WriteFile(source.Path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		got, e := ReadLocalOpenCodeFile(ctx, source, next.Cursor)
		if e == nil || !got.Partial || got.Reset || got.Cursor != next.Cursor || len(got.Records) != 0 {
			t.Fatalf("invalid file advanced: %+v %v", got, e)
		}
	}
	if err := os.Remove(source.Path); err != nil {
		t.Fatal(err)
	}
	missing, e := ReadLocalOpenCodeFile(ctx, source, next.Cursor)
	if !errors.Is(e, os.ErrNotExist) || !missing.Partial || missing.Cursor != next.Cursor || missing.Reset {
		t.Fatal("missing source destroyed cursor")
	}
}

func TestLocalOpenCodeDiscovery(t *testing.T) {
	root := t.TempDir()
	session := filepath.Join(root, "storage", "session", "project")
	msg := filepath.Join(root, "storage", "message", "ses_test")
	for _, dir := range []string{session, msg} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(session, "ses_test.json"), []byte(`{"id":"ses_test","directory":"/private"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(msg, "msg_test.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	sources, err := localOpenCodeFileSources(context.Background(), []string{root})
	if err != nil || len(sources) != 1 || sources[0].Path != filepath.Join(msg, "msg_test.json") || sources[0].Type != "json" {
		t.Fatalf("discovery: %d %v", len(sources), err)
	}
	encoded, _ := json.Marshal(sources)
	if strings.Contains(string(encoded), root) {
		t.Fatal("path leaked")
	}
	if err := os.RemoveAll(msg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(msg, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = localOpenCodeFileSources(context.Background(), []string{root})
	if err == nil || strings.Contains(err.Error(), root) {
		t.Fatal("discovery failure suppressed or path leaked")
	}
}

func TestLocalOpenCodeDiscoveryRejectsNonDirectoryMessageAncestor(t *testing.T) {
	root := t.TempDir()
	sessions := filepath.Join(root, "storage", "session")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessions, "ses_test.json"), []byte(`{"id":"ses_test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "storage", "message"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	found, err := localOpenCodeFileSources(context.Background(), []string{root})
	if err == nil || len(found) != 0 || strings.Contains(err.Error(), root) {
		t.Fatalf("malformed message ancestor accepted or disclosed: %+v %v", found, err)
	}
}

func TestLocalOpenCodeOversizeAndNullableUsage(t *testing.T) {
	source := openCodeFileFixture(t, `{"id":"msg_test","sessionID":"ses_test","role":"assistant","time":{"created":1795600000000},"tokens":{"input":null,"output":2}}`)
	read, err := ReadLocalOpenCodeFile(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 1 || read.Records[0].Usage.Input != nil || read.Records[0].Usage.Output == nil || *read.Records[0].Usage.Output != 2 {
		t.Fatal("nullable native counters were fabricated or lost")
	}
	for _, body := range []string{
		`{"id":"msg_test","sessionID":"ses_test","role":"assistant","time":{"created":1795600000000},"tokens":{"cache":{"read":-1}}}`,
		strings.Repeat("x", maxTranscriptLineSize+1),
	} {
		if err := os.WriteFile(source.Path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		failed, err := ReadLocalOpenCodeFile(context.Background(), source, read.Cursor)
		if err == nil || !failed.Partial || failed.Cursor != read.Cursor || failed.Reset || len(failed.Records) != 0 || strings.Contains(err.Error(), source.Path) {
			t.Fatal("bad or oversized file committed replacement")
		}
	}
}

func TestLocalOpenCodeDiscoveryRejectsUnreadableSessionTree(t *testing.T) {
	root := t.TempDir()
	sessions := filepath.Join(root, "storage", "session")
	if err := os.MkdirAll(filepath.Dir(sessions), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessions, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := localOpenCodeFileSources(context.Background(), []string{root})
	if err == nil || strings.Contains(err.Error(), root) {
		t.Fatal("session discovery error hidden or path leaked")
	}
}

func TestLocalOpenCodeEmptyFileIdentityFailsClosed(t *testing.T) {
	source := openCodeFileFixture(t, `{"id":"msg_test","sessionID":"ses_test","role":"assistant","time":{"created":1795600000000}}`)
	prior := ClockoliJSONLCursor{Offset: 1, SourceSize: 1, SourceID: "prior"}
	read, err := readLocalOpenCodeFile(context.Background(), source, prior, func(*os.File, os.FileInfo) (string, error) { return "", nil })
	if err == nil || !read.Partial || read.Reset || read.Cursor != prior || len(read.Records) != 0 || strings.Contains(err.Error(), source.Path) {
		t.Fatalf("unsupported identity accepted: %+v %v", read, err)
	}
}

func TestLocalOpenCodeFileInjectedMetadataTransitionFailsClosed(t *testing.T) {
	source := openCodeFileFixture(t, `{"id":"msg_test","sessionID":"ses_test","role":"user","time":{"created":1795600000000}}`)
	prior := ClockoliJSONLCursor{Offset: 1, SourceSize: 1, SourceID: "prior"}
	read, err := readLocalOpenCodeFile(context.Background(), source, prior, func(fh *os.File, info os.FileInfo) (string, error) {
		changed := info.ModTime().Add(time.Minute)
		if err := os.Chtimes(source.Path, changed, changed); err != nil {
			t.Fatal(err)
		}
		return clockoliJSONLFileID(fh, info)
	})
	if err == nil || !read.Partial || read.Reset || read.Cursor != prior || len(read.Records) != 0 || strings.Contains(err.Error(), source.Path) {
		t.Fatalf("metadata transition published: %+v %v", read, err)
	}
}

func TestLocalOpenCodeIndependentLargeNativeCounters(t *testing.T) {
	source := openCodeFileFixture(t, `{"id":"msg_test","sessionID":"ses_test","role":"assistant","time":{"created":1795600000000},"tokens":{"input":9223372036854775807,"output":9223372036854775807,"reasoning":2,"cache":{"write":1}}}`)
	read, err := ReadLocalOpenCodeFile(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 1 {
		t.Fatalf("native counters rejected: %v", err)
	}
	u := read.Records[0].Usage
	if u.Input == nil || *u.Input != 9223372036854775807 || u.Output == nil || *u.Output != 9223372036854775807 || u.Reasoning == nil || *u.Reasoning != 2 || u.CacheWrite == nil || *u.CacheWrite != 1 {
		t.Fatal("native counters were combined")
	}
}

func TestLocalOpenCodeDiscoveryRejectsBadSessionMetadata(t *testing.T) {
	root := t.TempDir()
	sessions := filepath.Join(root, "storage", "session", "project")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sessions, "ses_test.json")
	for _, body := range []string{"{", `{"id":"ses_other"}`, `{"version":1}`, `[]`, strings.Repeat("x", maxTranscriptLineSize+1)} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		found, err := localOpenCodeFileSources(context.Background(), []string{root})
		if err == nil || len(found) != 0 || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), body) {
			t.Fatalf("bad session accepted or disclosed: %v %v", found, err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	_, err := localOpenCodeFileSources(context.Background(), []string{root})
	if err == nil || strings.Contains(err.Error(), root) {
		t.Fatalf("unreadable session accepted: %v", err)
	}
}
