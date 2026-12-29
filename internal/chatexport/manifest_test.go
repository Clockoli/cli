package chatexport

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type claudeRoundTrip func(*http.Request) (*http.Response, error)

func (fn claudeRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestClaudeManifestLocalArchiveAndCachedReplay(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "conversations-000.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	w, err := z.Create("conversations.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("testdata", "claude-branch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "manifest-demo.json")
	body, _ := json.Marshal(map[string]any{"data_files": []map[string]string{{"category": "light_metadata", "filename": "light_metadata-000.zip", "export_url": "https://claude.ai/export/demo/download/other"}, {"category": "conversations", "filename": "conversations-000.zip", "export_url": "https://claude.ai/export/demo/download/one"}}})
	if err = os.WriteFile(manifest, body, 0600); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(root, "private-cache")
	read := func(dry bool) {
		t.Helper()
		prepared, cleanup, err := PrepareSource(context.Background(), manifest, cache, dry)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		selection, err := Discover(prepared, "")
		if err != nil || selection.Format != "claude" || len(selection.Files) != 1 {
			t.Fatalf("discovery: %+v %v", selection, err)
		}
		count := 0
		if err = Read(&selection, selection.Files[0], func(c Conversation) error { count += len(c.Messages); return nil }); err != nil || count != 5 {
			t.Fatalf("read count=%d: %v", count, err)
		}
	}
	read(true)
	if _, err = os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("dry run created cache: %v", err)
	}
	read(false)
	if _, err = os.Stat(archive); err != nil {
		t.Fatalf("changed original archive: %v", err)
	}
	if err = os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	read(false) // The one-use link is never fetched again.
}

func TestClaudeManifestRejectsUnsafeReference(t *testing.T) {
	root := t.TempDir()
	manifest := filepath.Join(root, "manifest-demo.json")
	for _, entry := range []map[string]string{
		{"category": "conversations", "filename": "../escape.zip", "export_url": "https://claude.ai/export/demo/download/one"},
		{"category": "conversations", "filename": "conversations-000.zip", "export_url": "https://example.test/export/demo/download/one"},
	} {
		body, _ := json.Marshal(map[string]any{"data_files": []map[string]string{entry}})
		if err := os.WriteFile(manifest, body, 0600); err != nil {
			t.Fatal(err)
		}
		if _, cleanup, err := PrepareSource(context.Background(), manifest, root, true); err == nil {
			cleanup()
			t.Fatal("accepted unsafe manifest reference")
		}
	}
}

func TestClaudeManifestDownloadErrorsDoNotExposeLink(t *testing.T) {
	link := "https://claude.ai/export/private/download/secret"
	for _, tc := range []struct {
		status int
		want   error
	}{{http.StatusForbidden, errClaudeBrowserRequired}, {http.StatusGone, errClaudeLinkExpired}} {
		client := &http.Client{Transport: claudeRoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader("denied")), Header: make(http.Header)}, nil
		})}
		err := downloadClaudePartWithClient(context.Background(), client, link, filepath.Join(t.TempDir(), "archive.zip"))
		if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("status %d: %v", tc.status, err)
		}
	}
}
