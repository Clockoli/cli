package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func codexContextFixture(t *testing.T, metadata string) LocalActivitySource {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	if err := os.WriteFile(path, []byte(metadata+"\n"+`{"type":"event_msg","payload":{"message":"private prompt"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}
}

func codexContextLine(repo, branch string) string {
	b, _ := json.Marshal(map[string]any{"type": "session_meta", "timestamp": "2026-01-02T03:04:05Z", "payload": map[string]any{
		"id": "session-123", "cwd": "/private/workspace", "git": map[string]any{"repository_url": repo, "branch": branch},
		"prompt": "never retain private prompt",
	}})
	return string(b)
}

func TestReadLocalCodexContextCoordinates(t *testing.T) {
	for _, tc := range []struct{ name, repo, branch, wantRepo, wantIssue string }{
		{"https", "https://github.com/Owner/Repo.git", "issue/123-fix", "owner/repo", "123"},
		{"ssh", "git@github.com:owner/repo.git", "456-fix", "owner/repo", "456"},
		{"bare issue", "https://github.com/a/b", "issue-7", "a/b", "7"},
		{"nonissue branch", "https://github.com/a/b", "feature/789-fix", "a/b", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := codexContextFixture(t, codexContextLine(tc.repo, tc.branch))
			got, err := ReadLocalCodexContext(context.Background(), source)
			if err != nil {
				t.Fatal(err)
			}
			if got != (CodexContext{SessionID: "session-123", StartedMS: 1767323045000, Repository: tc.wantRepo, BranchIssue: tc.wantIssue}) {
				t.Fatalf("unexpected context: %#v", got)
			}
			serialized, _ := json.Marshal(got)
			for _, private := range []string{source.Path, "/private/workspace", "private prompt", tc.branch} {
				if strings.Contains(string(serialized), private) {
					t.Fatal("private metadata exposed")
				}
			}
		})
	}
}

func TestReadLocalCodexContextRejectsCoordinatesAndAmbiguousBranches(t *testing.T) {
	for _, repo := range []string{"https://token@github.com/a/b", "https://github.com/a/b?token=secret", "https://github.com/a/b#ref", "http://github.com/a/b", "https://github.com.evil/a/b", "https://github.com/a/b/extra", "https://github.com/a/.git", "https://github.com/a/b%2Fc", "git@evil.com:a/b", "ssh://git@github.com/a/b", "git@github.com:a/b/extra", "https://github.com/a/b/", "https://github.com/a/b.git.git"} {
		t.Run(repo, func(t *testing.T) {
			got, err := ReadLocalCodexContext(context.Background(), codexContextFixture(t, codexContextLine(repo, "123-fix")))
			if err != nil || got.Repository != "" || got.BranchIssue != "" {
				t.Fatalf("must omit invalid repository: %#v, %v", got, err)
			}
		})
	}
	for _, branch := range []string{"0-fix", "01-fix", "123abc", "prefix-123", "issue/123/other", "123-456", "123-fix-456", "issue/123-456", "123_fix", "123-", "123-FOO", "123\nsecret"} {
		t.Run(branch, func(t *testing.T) {
			got, err := ReadLocalCodexContext(context.Background(), codexContextFixture(t, codexContextLine("https://github.com/a/b", branch)))
			if err != nil || got.BranchIssue != "" {
				t.Fatalf("must omit ambiguous branch: %#v, %v", got, err)
			}
		})
	}
}

func TestReadLocalCodexContextRejectsMalformedAndOversize(t *testing.T) {
	for _, line := range []string{`not-json`, `{"type":"event_msg","payload":{"id":"session-123"}}`, `{"type":"session_meta","payload":{"id":123}}`, `{"type":"session_meta","payload":{"id":"","git":{}}}`, `{"type":"session_meta","payload":{"id":"session-123"}}`, codexContextLine("https://github.com/a/b", "123") + strings.Repeat("x", 70*1024)} {
		source := codexContextFixture(t, line)
		got, err := ReadLocalCodexContext(context.Background(), source)
		if err == nil || got != (CodexContext{}) {
			t.Fatalf("invalid metadata accepted: %#v %v", got, err)
		}
		if strings.Contains(err.Error(), source.Path) || strings.Contains(err.Error(), line) {
			t.Fatal("error exposed source")
		}
	}
	source := codexContextFixture(t, codexContextLine("https://github.com/a/b", "123"))
	if err := os.WriteFile(source.Path, []byte(codexContextLine("https://github.com/a/b", "123")), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadLocalCodexContext(context.Background(), source); err == nil || got != (CodexContext{}) {
		t.Fatalf("incomplete line accepted: %#v %v", got, err)
	}
}

func TestReadLocalCodexContextCancellationAndChangedSource(t *testing.T) {
	source := codexContextFixture(t, codexContextLine("https://github.com/a/b", "123"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := ReadLocalCodexContext(ctx, source)
	if !errors.Is(err, context.Canceled) || got != (CodexContext{}) {
		t.Fatalf("cancellation: %#v %v", got, err)
	}
	for _, action := range []string{"rewrite", "replace", "cancel"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			got, err := readLocalCodexContextWithPeekHook(ctx, source, func() {
				switch action {
				case "rewrite":
					_ = os.WriteFile(source.Path, []byte(codexContextLine("https://github.com/c/d", "456")+"\n"), 0600)
				case "replace":
					other := filepath.Join(t.TempDir(), "replacement")
					_ = os.WriteFile(other, []byte(codexContextLine("https://github.com/a/b", "123")+"\n"), 0600)
					if err := replacePinnedFixture(other, source.Path); err != nil {
						t.Fatal(err)
					}
				case "cancel":
					cancel()
				}
			})
			if got != (CodexContext{}) || err == nil {
				t.Fatalf("changed source accepted: %#v %v", got, err)
			}
			if action == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation not preserved: %v", err)
			}
		})
	}
}

func TestReadLocalCodexContextRejectsSameSizeRewriteWithRestoredMtime(t *testing.T) {
	source := codexContextFixture(t, codexContextLine("https://github.com/a/b", "123"))
	info, err := os.Stat(source.Path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readLocalCodexContextWithPeekHook(context.Background(), source, func() {
		content, readErr := os.ReadFile(source.Path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		updated := strings.Replace(string(content), "github.com/a/b", "github.com/c/d", 1)
		if len(updated) != len(content) {
			t.Fatal("fixture changed size")
		}
		if writeErr := os.WriteFile(source.Path, []byte(updated), 0600); writeErr != nil {
			t.Fatal(writeErr)
		}
		if timeErr := os.Chtimes(source.Path, info.ModTime(), info.ModTime()); timeErr != nil {
			t.Fatal(timeErr)
		}
	})
	if err == nil || got != (CodexContext{}) {
		t.Fatalf("same-size rewrite accepted: %#v %v", got, err)
	}
}

func TestVerifyLocalCodexContextSourceCommittedPrefix(t *testing.T) {
	source := codexContextFixture(t, codexContextLine("https://github.com/Owner/Repo", "issue/123"))
	read, err := ReadClockoliJSONLSource(context.Background(), source.Path, ClockoliJSONLCursor{}, func(int64, bool, []byte) error { return nil })
	if err != nil || read.Partial || read.Cursor.Offset == 0 || read.Cursor.SourceID == "" {
		t.Fatalf("fixture needs real committed SHA cursor and identity: %#v %v", read, err)
	}
	prior := read.Cursor
	check := func(want bool) {
		t.Helper()
		err := VerifyLocalCodexContextSource(context.Background(), source, prior)
		if (err == nil) != want {
			t.Fatalf("verification result unexpected: valid=%v err=%v", want, err)
		}
		if err != nil && strings.Contains(err.Error(), source.Path) {
			t.Fatal("source path leaked")
		}
	}
	check(true)
	for _, broken := range []ClockoliJSONLCursor{
		{}, {Offset: prior.Offset, SourceSize: prior.SourceSize, PrefixSHA256: prior.PrefixSHA256},
		{Offset: prior.Offset + 1, SourceSize: prior.SourceSize, PrefixSHA256: prior.PrefixSHA256, SourceID: prior.SourceID},
		{Offset: prior.Offset, SourceSize: prior.SourceSize, PrefixSHA256: strings.Repeat("0", 64), SourceID: prior.SourceID},
		{Offset: prior.Offset, SourceSize: prior.SourceSize, PrefixSHA256: prior.PrefixSHA256, SourceID: strings.Repeat("0", 64)},
		{Offset: 128*1024*1024 + 1, SourceSize: 128*1024*1024 + 1, PrefixSHA256: prior.PrefixSHA256, SourceID: prior.SourceID},
	} {
		if err := VerifyLocalCodexContextSource(context.Background(), source, broken); err == nil {
			t.Fatalf("unsafe cursor accepted: offset=%d", broken.Offset)
		}
	}
	content, err := os.ReadFile(source.Path)
	if err != nil {
		t.Fatal(err)
	}
	updated := bytes.Replace(content, []byte("Owner/Repo"), []byte("Other/Repo"), 1)
	if len(updated) != len(content) {
		t.Fatal("same-size fixture invalid")
	}
	if err := os.WriteFile(source.Path, updated, 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.WriteFile(source.Path, content, 0600); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := os.Truncate(source.Path, codexContextVerificationLimit+1); err != nil {
		t.Fatal(err)
	}
	check(false) // reject an oversized current file without reading its tail
	if err := os.Truncate(source.Path, int64(len(content))); err != nil {
		t.Fatal(err)
	}
	check(true)
	replacement := filepath.Join(t.TempDir(), "replacement")
	if err := os.WriteFile(replacement, content, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, source.Path); err != nil {
		t.Fatal(err)
	}
	check(false)
}
