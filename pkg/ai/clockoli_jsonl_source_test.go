package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClockoliJSONLSourceIncremental(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	first := "{\"n\":1}\n{\"n\":2}\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	var got []string
	var starts []int64
	var resets []bool
	collect := func(start int64, reset bool, line []byte) error {
		starts = append(starts, start)
		resets = append(resets, reset)
		got = append(got, string(line))
		return nil
	}
	read := func(prev ClockoliJSONLCursor) ClockoliJSONLReadResult {
		t.Helper()
		r, err := ReadClockoliJSONLSource(context.Background(), path, prev, collect)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := read(ClockoliJSONLCursor{})
	if r.Reset || r.Partial || len(got) != 2 || len(starts) != 2 || starts[0] != 0 || starts[1] != 8 || resets[0] || resets[1] || r.Cursor.Offset != int64(len(first)) || r.Cursor.SourceSize != int64(len(first)) {
		t.Fatalf("first: %+v lines=%v", r, got)
	}
	sum := sha256.Sum256([]byte(first))
	if r.Cursor.PrefixSHA256 != hex.EncodeToString(sum[:]) || r.Cursor.SourceID == "" {
		t.Fatalf("fingerprint/identity missing: %+v", r.Cursor)
	}
	if id, err := hex.DecodeString(r.Cursor.SourceID); err != nil || len(id) != sha256.Size {
		t.Fatal("source identity must be a private fixed-size digest")
	}
	encoded, err := json.Marshal(r.Cursor)
	if err != nil || strings.Contains(string(encoded), path) || strings.Contains(string(encoded), `"n"`) {
		t.Fatalf("cursor leaked source contents/path: %q, err=%v", encoded, err)
	}
	got = nil
	same := read(r.Cursor)
	if same.Reset || same.Partial || len(got) != 0 || same.Cursor != r.Cursor {
		t.Fatalf("unchanged: %+v lines=%v", same, got)
	}
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString("{\"n\":3}\n{\"n\":4}")
	if err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	appended := read(same.Cursor)
	if appended.Reset || !appended.Partial || len(got) != 1 || starts[len(starts)-1] != int64(len(first)) || resets[len(resets)-1] || got[0] != "{\"n\":3}\n" || appended.Cursor.Offset != int64(len(first)+len("{\"n\":3}\n")) || appended.Cursor.SourceSize <= appended.Cursor.Offset || appended.Cursor.SourceID != same.Cursor.SourceID {
		t.Fatalf("append: %+v lines=%v", appended, got)
	}
	got = nil
	stalled := read(appended.Cursor)
	if !stalled.Partial || len(got) != 0 || stalled.Cursor != appended.Cursor {
		t.Fatalf("incomplete unchanged: %+v lines=%v", stalled, got)
	}
	fh, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString("\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	finished := read(stalled.Cursor)
	if finished.Reset || finished.Partial || len(got) != 1 || got[0] != "{\"n\":4}\n" {
		t.Fatalf("finished: %+v lines=%v", finished, got)
	}
	// A same-length historical edit must force a replay, not just parse the tail.
	changed := strings.Replace(first, `"n":1`, `"n":9`, 1) + "{\"n\":3}\n{\"n\":4}\n"
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	got = nil
	rewritten := read(finished.Cursor)
	if !rewritten.Reset || len(got) != 4 || got[0] != "{\"n\":9}\n" || starts[len(starts)-4] != 0 || !resets[len(resets)-4] || !resets[len(resets)-1] {
		t.Fatalf("rewritten: %+v lines=%v", rewritten, got)
	}
	if err := os.WriteFile(path, []byte("{\"n\":0}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got = nil
	truncated := read(rewritten.Cursor)
	if !truncated.Reset || len(got) != 1 || truncated.Cursor.Offset != 8 {
		t.Fatalf("truncated: %+v lines=%v", truncated, got)
	}
	// Atomic replacement is a new source even if its byte contents match.
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte("{\"n\":0}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	got = nil
	replaced := read(truncated.Cursor)
	if !replaced.Reset || len(got) != 1 || replaced.Cursor.SourceID == truncated.Cursor.SourceID {
		t.Fatalf("replaced: %+v lines=%v", replaced, got)
	}
}

func TestClockoliJSONLSourceEmptyAtomicReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	collect := func(int64, bool, []byte) error {
		t.Fatal("empty source produced a line")
		return nil
	}
	before, err := ReadClockoliJSONLSource(context.Background(), path, ClockoliJSONLCursor{}, collect)
	if err != nil || before.Cursor.SourceID == "" {
		t.Fatalf("initial empty source identity missing: %+v err=%v", before, err)
	}
	replacement := path + ".new"
	if err := os.WriteFile(replacement, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	after, err := ReadClockoliJSONLSource(context.Background(), path, before.Cursor, collect)
	if err != nil || !after.Reset || after.Partial || after.Cursor.Offset != 0 ||
		after.Cursor.SourceID == "" || after.Cursor.SourceID == before.Cursor.SourceID {
		t.Fatalf("identical empty replacement must reset: before=%+v after=%+v err=%v", before, after, err)
	}
}

func TestClockoliJSONLSourceStopsAtGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	prefix := "{\"ok\":1}\n"
	bad := "not-json\n"
	if err := os.WriteFile(path, []byte(prefix+bad+"{\"ok\":2}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	count := 0
	callback := func(_ int64, _ bool, line []byte) error {
		count++
		if string(line) == bad {
			return errors.New("synthetic parse failure")
		}
		return nil
	}
	r, err := ReadClockoliJSONLSource(context.Background(), path, ClockoliJSONLCursor{}, callback)
	if !errors.Is(err, ErrClockoliJSONLCallback) || !r.Partial || count != 2 || r.Cursor.Offset != int64(len(prefix)) {
		t.Fatalf("failure: %+v count=%d err=%v", r, count, err)
	}
	count = 0
	r2, err := ReadClockoliJSONLSource(context.Background(), path, r.Cursor, callback)
	if !errors.Is(err, ErrClockoliJSONLCallback) || !r2.Partial || r2.Cursor.Offset != r.Cursor.Offset || count != 1 {
		t.Fatalf("retry: %+v count=%d err=%v", r2, count, err)
	}
	large := prefix + strings.Repeat("x", maxTranscriptLineSize+1) + "\n{\"ok\":2}\n"
	if err := os.WriteFile(path, []byte(large), 0600); err != nil {
		t.Fatal(err)
	}
	count = 0
	r3, err := ReadClockoliJSONLSource(context.Background(), path, ClockoliJSONLCursor{}, callback)
	if !errors.Is(err, ErrClockoliJSONLLineTooLong) || !r3.Partial || count != 1 || r3.Cursor.Offset != int64(len(prefix)) {
		t.Fatalf("oversized: %+v count=%d err=%v", r3, count, err)
	}
}

func TestClockoliJSONLSourceByteBudgetResumesAtLine(t *testing.T) {
	private := "private-transcript-content"
	path := filepath.Join(t.TempDir(), "private-path.jsonl")
	line := `{"content":"` + private + `"}` + "\n"
	if err := os.WriteFile(path, []byte(line+line+line), 0600); err != nil {
		t.Fatal(err)
	}
	var offsets []int64
	var cursor ClockoliJSONLCursor
	for i := 0; i < 3; i++ {
		read, err := readClockoliJSONLSourceWithBudget(context.Background(), path, cursor, func(start int64, _ bool, _ []byte) error {
			offsets = append(offsets, start)
			return nil
		}, clockoliJSONLBudget{Records: 2, Bytes: int64(len(line) + 1)})
		if i < 2 && (!errors.Is(err, ErrClockoliJSONLBudget) || !read.Partial) {
			t.Fatalf("budget not explicit: %+v %v", read, err)
		}
		if i == 2 && (err != nil || read.Partial) {
			t.Fatalf("last batch: %+v %v", read, err)
		}
		if read.Cursor.Offset != int64((i+1)*len(line)) || read.Reset || strings.Contains(budgetErrorText(err), path) || strings.Contains(budgetErrorText(err), private) {
			t.Fatalf("unsafe or skipped prefix: %+v %v", read, err)
		}
		cursor = read.Cursor
	}
	if len(offsets) != 3 || offsets[0] != 0 || offsets[1] != int64(len(line)) || offsets[2] != int64(2*len(line)) {
		t.Fatalf("lost/duplicate lines: %v", offsets)
	}
}

func budgetErrorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestClockoliJSONLSourceEmptyAndSafeErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic-sensitive-name.jsonl")
	callback := func(int64, bool, []byte) error { return errors.New("sensitive transcript bytes") }
	_, err := ReadClockoliJSONLSource(context.Background(), path, ClockoliJSONLCursor{}, callback)
	if !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), path) {
		t.Fatalf("missing source error: %v", err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := ReadClockoliJSONLSource(context.Background(), path, ClockoliJSONLCursor{}, callback)
	if err != nil || result.Partial || result.Cursor.Offset != 0 || result.Cursor.SourceSize != 0 || result.Cursor.PrefixSHA256 != hex.EncodeToString(sha256.New().Sum(nil)) {
		t.Fatalf("empty source: %+v err=%v", result, err)
	}
	if err := os.WriteFile(path, []byte("sensitive transcript bytes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err = ReadClockoliJSONLSource(context.Background(), path, result.Cursor, callback)
	if !errors.Is(err, ErrClockoliJSONLCallback) || strings.Contains(err.Error(), "sensitive") || result.Cursor.Offset != 0 || !result.Partial {
		t.Fatalf("callback error: %+v err=%v", result, err)
	}
}

func TestClockoliJSONLSourceCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	if err := os.WriteFile(path, []byte("{\"n\":1}\n{\"n\":2}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := 0
	_, err := ReadClockoliJSONLSource(ctx, path, ClockoliJSONLCursor{}, func(int64, bool, []byte) error { called++; return nil })
	if !errors.Is(err, context.Canceled) || called != 0 {
		t.Fatalf("pre-cancel: %v calls=%d", err, called)
	}
	ctx, cancel = context.WithCancel(context.Background())
	r, err := ReadClockoliJSONLSource(ctx, path, ClockoliJSONLCursor{}, func(int64, bool, []byte) error { called++; cancel(); return nil })
	if !errors.Is(err, context.Canceled) || !r.Partial || called != 1 || r.Cursor != (ClockoliJSONLCursor{}) {
		t.Fatalf("mid-cancel: %+v calls=%d err=%v", r, called, err)
	}
}

func TestClockoliJSONLSourceInvalidatesErrorPrefixAfterConcurrentRewrite(t *testing.T) {
	for _, reject := range []bool{true, false} {
		t.Run(map[bool]string{true: "callback-error", false: "cancellation"}[reject], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "private.jsonl")
			original := []byte("{\"n\":1}\n{\"n\":2}\n")
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			called := 0
			r, err := ReadClockoliJSONLSource(ctx, path, ClockoliJSONLCursor{}, func(int64, bool, []byte) error {
				called++
				if called == 1 {
					return nil // One apparently commit-able record before the rewrite.
				}
				// Keep size and timestamp identical to catch in-place rewrites.
				if writeErr := os.WriteFile(path, []byte("{\"n\":9}\n{\"n\":2}\n"), 0600); writeErr != nil {
					t.Fatal(writeErr)
				}
				if writeErr := os.Chtimes(path, before.ModTime(), before.ModTime()); writeErr != nil {
					t.Fatal(writeErr)
				}
				if reject {
					return errors.New("private callback contents")
				}
				cancel()
				return nil
			})
			if err == nil || !r.Partial || r.Cursor != (ClockoliJSONLCursor{}) || strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "private callback") {
				t.Fatalf("concurrent rewrite must invalidate error cursor: %+v err=%v", r, err)
			}
		})
	}
}

func TestClockoliJSONLSourceRejectsAtomicReplaceDuringSuccessfulRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private.jsonl")
	data := []byte("{\"n\":1}\n{\"n\":2}\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	called := 0
	blocked := false
	r, err := ReadClockoliJSONLSource(context.Background(), path, ClockoliJSONLCursor{}, func(int64, bool, []byte) error {
		called++
		if called == 1 {
			replacement := path + ".new"
			if writeErr := os.WriteFile(replacement, data, 0600); writeErr != nil {
				t.Fatal(writeErr)
			}
			if renameErr := os.Rename(replacement, path); renameErr != nil {
				blocked = windowsLockedRename(t, renameErr)
				if !blocked {
					t.Fatal(renameErr)
				}
			}
		}
		return nil
	})
	if blocked {
		atPath, readErr := os.ReadFile(path)
		if err != nil || readErr != nil || called != 2 || r.Cursor.Offset != int64(len(data)) || string(atPath) != string(data) {
			t.Fatalf("locked source did not retain original complete read: %+v %v %v", r, err, readErr)
		}
		return
	}
	if err == nil || r.Cursor != (ClockoliJSONLCursor{}) || strings.Contains(err.Error(), path) {
		t.Fatalf("detached file cannot return a commit cursor: %+v err=%v", r, err)
	}
}
