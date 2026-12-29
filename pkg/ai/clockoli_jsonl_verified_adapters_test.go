package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"os"
	"path/filepath"
	"strings"
	"testing"
)

func verificationKey() []byte { return []byte("synthetic-hmac-key-for-tests-only") }

func verifiedPrefix(t *testing.T, path string, c ClockoliJSONLCursor, chunk int64) ClockoliJSONLVerification {
	t.Helper()
	var proof ClockoliJSONLVerification
	for {
		next, done, e := VerifyClockoliJSONLPrefixChunk(context.Background(), path, c, proof, verificationKey(), chunk)
		if e != nil {
			t.Fatal(e)
		}
		proof = next
		if done {
			return proof
		}
	}
}

func TestClockoliJSONLLargeSparsePrefixBoundedResume(t *testing.T) {
	if testing.Short() {
		t.Skip("streaming sparse >1GiB prefix")
	}
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	const offset = int64(1<<30) + 64
	if e = f.Truncate(offset); e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteAt([]byte("\n"), offset-1); e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteAt([]byte("{\"new\":1}\n"), offset); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	h := sha256.New()
	zeros := make([]byte, 1<<20)
	for i := int64(0); i < (offset-1)/int64(len(zeros)); i++ {
		_, _ = h.Write(zeros)
	}
	_, _ = h.Write(zeros[:(offset-1)%int64(len(zeros))])
	_, _ = h.Write([]byte("\n"))
	c := ClockoliJSONLCursor{Offset: offset, SourceSize: offset, PrefixSHA256: hex.EncodeToString(h.Sum(nil))}
	proof := verifiedPrefix(t, path, c, 64<<20)
	var lines int
	r, e := readClockoliJSONLSourceWithProof(context.Background(), path, c, func(start int64, _ bool, line []byte) error {
		if start != offset || string(line) != "{\"new\":1}\n" {
			t.Fatal("wrong new record")
		}
		lines++
		return nil
	}, clockoliJSONLBudget{Records: 2, Bytes: 1024}, maxTranscriptLineSize, proof, verificationKey())
	if e != nil || lines != 1 || r.Cursor.Offset <= offset || r.Verification.Offset != r.Cursor.Offset {
		t.Fatalf("bounded read: lines=%d offset=%d err=%v", lines, r.Cursor.Offset, e)
	}
	_, done, e := VerifyClockoliJSONLPrefixChunk(context.Background(), path, r.Cursor, r.Verification, verificationKey(), 1)
	if e != nil || !done {
		t.Fatalf("cannot resume verified parse: done=%v err=%v", done, e)
	}
}

func TestClockoliJSONLVerificationRejectsRestoredMtimeAndReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	payload := []byte("{\"n\":1}\n")
	if e := os.WriteFile(path, payload, 0600); e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(payload)
	c := ClockoliJSONLCursor{Offset: int64(len(payload)), SourceSize: int64(len(payload)), PrefixSHA256: hex.EncodeToString(sum[:])}
	original, e := os.Stat(path)
	if e != nil {
		t.Fatal(e)
	}
	proof := verifiedPrefix(t, path, c, 3)
	f, e := os.OpenFile(path, os.O_WRONLY, 0)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteAt([]byte("9"), 5); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	if e = os.Chtimes(path, original.ModTime(), original.ModTime()); e != nil {
		t.Fatal(e)
	}
	if _, _, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, c, proof, verificationKey(), 3); e == nil {
		t.Fatal("restored mtime bypassed physical version")
	}
	if r, e := readClockoliJSONLSourceWithProof(context.Background(), path, c, func(int64, bool, []byte) error { return nil }, clockoliJSONLBudget{Records: 1, Bytes: 128}, maxTranscriptLineSize, proof, verificationKey()); e == nil || r.Cursor.Offset != 0 {
		t.Fatalf("stale proof accepted: %+v %v", r, e)
	}
	// Append and historical rewrite must not treat the append as proof of prefix integrity.
	f, e = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteString("{\"n\":3}\n"); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	if _, _, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, c, proof, verificationKey(), 3); e == nil {
		t.Fatal("append and rewrite accepted")
	}
	replacement := path + ".new"
	if e = os.WriteFile(replacement, payload, 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(replacement, path); e != nil {
		t.Fatal(e)
	}
	if _, _, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, c, proof, verificationKey(), 3); e == nil {
		t.Fatal("replacement accepted")
	}
	if e = os.Truncate(path, 2); e != nil {
		t.Fatal(e)
	}
	if _, _, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, c, ClockoliJSONLVerification{}, verificationKey(), 3); e == nil {
		t.Fatal("truncation accepted")
	}
}

func TestClockoliJSONLVerifiedReadRejectsInFlightRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	first := []byte("{\"n\":1}\n")
	if err := os.WriteFile(path, append(append([]byte{}, first...), []byte("{\"n\":2}\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(first)
	cursor := ClockoliJSONLCursor{Offset: int64(len(first)), SourceSize: int64(len(first)), PrefixSHA256: hex.EncodeToString(sum[:])}
	proof := verifiedPrefix(t, path, cursor, 2)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := readClockoliJSONLSourceWithProof(context.Background(), path, cursor, func(int64, bool, []byte) error {
		f, openErr := os.OpenFile(path, os.O_WRONLY, 0)
		if openErr != nil {
			return openErr
		}
		_, writeErr := f.WriteAt([]byte("9"), 5)
		if closeErr := f.Close(); writeErr == nil {
			writeErr = closeErr
		}
		if writeErr != nil {
			return writeErr
		}
		return os.Chtimes(path, before.ModTime(), before.ModTime())
	}, clockoliJSONLBudget{Records: 2, Bytes: 128}, maxTranscriptLineSize, proof, verificationKey())
	if err == nil || !r.Partial || r.Cursor != (ClockoliJSONLCursor{}) || r.Verification != (ClockoliJSONLVerification{}) {
		t.Fatalf("unstable read accepted: %+v %v", r, err)
	}
}

func TestClockoliJSONLVerifiedAdaptersAndCorruptedSeed(t *testing.T) {
	codex := LocalActivitySource{Harness: "codex", Type: "jsonl", Path: filepath.Join(t.TempDir(), "c.jsonl")}
	cdata := `{"type":"session_meta","payload":{"id":"s"}}` + "\n" + `{"type":"event_msg","timestamp":"2026-01-01T00:00:00Z","payload":{"type":"user_message"}}` + "\n"
	if e := os.WriteFile(codex.Path, []byte(cdata), 0600); e != nil {
		t.Fatal(e)
	}
	p := verifiedPrefix(t, codex.Path, ClockoliJSONLCursor{}, 3)
	got, e := ReadLocalCodexSourceVerified(context.Background(), codex, ClockoliJSONLCursor{}, p, verificationKey())
	if e != nil || len(got.Records) != 1 || got.Verification.Offset != got.Cursor.Offset {
		t.Fatalf("codex: %+v %v", got, e)
	}
	claude := LocalActivitySource{Harness: "claude", Type: "jsonl", Path: filepath.Join(t.TempDir(), "a.jsonl")}
	marker := "SENSITIVE_SESSION_PROMPT_5mZr9"
	first := `{"type":"user","timestamp":"2026-01-01T00:00:00Z","sessionId":"` + marker + `","message":{"role":"user","content":[{"type":"text","text":"` + marker + `"}]}}` + "\n"
	if e = os.WriteFile(claude.Path, []byte(first), 0600); e != nil {
		t.Fatal(e)
	}
	cp := verifiedPrefix(t, claude.Path, ClockoliJSONLCursor{}, 3)
	a, e := ReadLocalClaudeSourceVerified(context.Background(), claude, ClockoliJSONLCursor{}, cp, verificationKey())
	if e != nil || len(a.Records) != 1 || a.Verification.Offset != a.Cursor.Offset {
		t.Fatalf("claude initial: %+v %v", a, e)
	}
	assertSafeCheckpoint(t, a.Verification, marker)
	appendLine := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"id":"m","role":"assistant"}}` + "\n"
	f, e := os.OpenFile(claude.Path, os.O_APPEND|os.O_WRONLY, 0)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteString(appendLine); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	cp = verifiedPrefix(t, claude.Path, a.Cursor, 11)
	b, e := ReadLocalClaudeSourceVerified(context.Background(), claude, a.Cursor, cp, verificationKey())
	if e != nil || len(b.Records) != 1 || b.Records[0].SessionID != marker || b.Verification.Offset != b.Cursor.Offset {
		t.Fatalf("claude resumed: %+v %v", b, e)
	}
	assertSafeCheckpoint(t, b.Verification, marker)
	cp.HashState = "forged" // MAC detects a corrupt trusted checkpoint
	r, e := ReadLocalClaudeSourceVerified(context.Background(), claude, a.Cursor, cp, verificationKey())
	if e == nil || !r.Partial || len(r.Records) != 0 || strings.Contains(e.Error(), claude.Path) {
		t.Fatalf("corrupt seed accepted: %+v %v", r, e)
	}

}
