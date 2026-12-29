package ai

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestClockoliCommittedJSONLGrowthAndReconciliation(t *testing.T) {
	for _, agent := range []string{"codex", "claude"} {
		t.Run(agent, func(t *testing.T) {
			for _, damage := range []string{"rewrite", "truncate", "replace", "boundary"} {
				t.Run(damage, func(t *testing.T) {
					ctx := context.Background()
					path := filepath.Join(t.TempDir(), "session.jsonl")
					first := []byte("{\"type\":\"user\"}\n")
					if err := os.WriteFile(path, first, 0600); err != nil {
						t.Fatal(err)
					}
					appendBytes := func(data string) {
						t.Helper()
						f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := f.WriteString(data); err != nil {
							t.Fatal(err)
						}
						if err := f.Close(); err != nil {
							t.Fatal(err)
						}
					}
					codex := agent == "codex"
					read, err := readClockoliJSONLSourceWithProofCodex(WithClockoliJSONLAppend(ctx), path, ClockoliJSONLCursor{}, func(int64, bool, []byte) error {
						appendBytes(`{"type":`)
						return nil
					}, defaultClockoliJSONLBudget(), maxTranscriptLineSize, ClockoliJSONLVerification{}, nil, codex)
					if err != nil || !read.Partial || read.Cursor.Offset != int64(len(first)) {
						t.Fatalf("commit during append: %+v %v", read, err)
					}
					prefix := NewCommittedJSONL(path, read.Cursor)
					called := 0
					err = prefix.Walk(ctx, codex, func(offset int64, line []byte) error {
						called++
						if offset != 0 || string(line) != string(first) {
							t.Fatalf("unexpected committed record: %d %q", offset, line)
						}
						appendBytes("\"assistant\"}\n")
						return nil
					})
					if err != nil || called != 1 || prefix.Bytes != read.Cursor.Offset {
						t.Fatalf("bounded walk: %d %d %v", called, prefix.Bytes, err)
					}
					appendBytes("{}\n")
					if err := prefix.Verify(ctx); err != nil {
						t.Fatal(err)
					}
					before := prefix.Bytes
					if err := prefix.Verify(ctx); err != nil || prefix.Bytes != before {
						t.Fatalf("unchanged recheck read the prefix again: %d %v", prefix.Bytes-before, err)
					}
					switch damage {
					case "rewrite":
						f, err := os.OpenFile(path, os.O_WRONLY, 0600)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := f.WriteAt([]byte("U"), 9); err != nil {
							t.Fatal(err)
						}
						if err := f.Close(); err != nil {
							t.Fatal(err)
						}
					case "truncate":
						if err := os.Truncate(path, 1); err != nil {
							t.Fatal(err)
						}
					case "replace":
						if err := os.Rename(path, path+".old"); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, first, 0600); err != nil {
							t.Fatal(err)
						}
					case "boundary":
						bad := read.Cursor
						bad.Offset--
						prefix = NewCommittedJSONL(path, bad)
					}
					if err := prefix.Verify(ctx); !errors.Is(err, ErrCommittedJSONLChanged) {
						t.Fatalf("damaged prefix accepted: %v", err)
					}
				})
			}
		})
	}
}
