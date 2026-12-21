package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The old prefix is intentionally not parseable as Claude JSONL: a verified
// seeded resume must not inspect it, while verification itself may read <=63
// unaligned tail bytes. The prefix is large enough to expose accidental scans.
func TestClaudeVerifiedNativeSessionSeedSkipsPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const prefixSize = int64(8<<20) + 7
	if err = f.Truncate(prefixSize); err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte{'\n'}, prefixSize-1); err != nil {
		t.Fatal(err)
	}
	first := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"id":"m1","role":"assistant"}}` + "\n"
	updated := `{"type":"user","timestamp":"2026-01-01T00:00:02Z","sessionId":"new-session","message":{"role":"user"}}` + "\n"
	last := `{"type":"assistant","timestamp":"2026-01-01T00:00:03Z","message":{"id":"m2","role":"assistant"}}` + "\n"
	if _, err = f.WriteAt([]byte(first+updated+last), prefixSize); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	zeros := make([]byte, 64<<10)
	for n := int64(0); n < (prefixSize-1)/int64(len(zeros)); n++ {
		_, _ = h.Write(zeros)
	}
	_, _ = h.Write(zeros[:(prefixSize-1)%int64(len(zeros))])
	_, _ = h.Write([]byte{'\n'})
	cursor := ClockoliJSONLCursor{Offset: prefixSize, SourceSize: prefixSize, PrefixSHA256: hex.EncodeToString(h.Sum(nil))}
	proof := verifiedPrefix(t, path, cursor, 1<<20)
	source := LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	seed := "SENSITIVE_NATIVE_SESSION_SEED"
	got, err := ReadLocalClaudeSourceVerifiedWithSessionSeed(context.Background(), source, cursor, proof, verificationKey(), seed)
	if err != nil || got.Partial || len(got.Records) != 3 || got.Records[0].SessionID != seed || got.Records[1].SessionID != "new-session" || got.Records[2].SessionID != "new-session" || got.Cursor.Offset <= cursor.Offset || got.Verification.Offset != got.Cursor.Offset {
		t.Fatalf("seeded resume: records=%+v cursor=%+v partial=%v err=%v", got.Records, got.Cursor, got.Partial, err)
	}
	serialized, err := json.Marshal(got.Verification)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serialized), seed) || strings.Contains(string(serialized), "new-session") {
		t.Fatal("session ID leaked into verification")
	}
	// Without a native seed the existing strict reconstruction rejects the
	// malformed committed prefix, rather than silently attributing it.
	if fallback, err := ReadLocalClaudeSourceVerified(context.Background(), source, cursor, proof, verificationKey()); err == nil || !fallback.Partial || len(fallback.Records) != 0 {
		t.Fatalf("empty-seed fallback changed: %+v %v", fallback, err)
	}
}

func TestClaudeVerifiedNativeSessionSeedRejectsUnprovenOrStalePrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	prefix := []byte("{\"type\":\"user\",\"timestamp\":\"2026-01-01T00:00:00Z\",\"sessionId\":\"real\"}\n")
	if err := os.WriteFile(path, append(append([]byte{}, prefix...), []byte("{\"type\":\"assistant\",\"timestamp\":\"2026-01-01T00:00:01Z\"}\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(prefix)
	cursor := ClockoliJSONLCursor{Offset: int64(len(prefix)), SourceSize: int64(len(prefix)), PrefixSHA256: hex.EncodeToString(sum[:])}
	proof := verifiedPrefix(t, path, cursor, 64)
	source := LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	for _, bad := range []ClockoliJSONLVerification{{}, func() ClockoliJSONLVerification { p := proof; p.MAC = "forged"; return p }(), func() ClockoliJSONLVerification { p := proof; p.CursorSHA256 = strings.Repeat("0", 64); return p }()} {
		got, err := ReadLocalClaudeSourceVerifiedWithSessionSeed(context.Background(), source, cursor, bad, verificationKey(), "wrong")
		if err == nil || !got.Partial || len(got.Records) != 0 || got.Cursor.Offset != 0 {
			t.Fatalf("unproven seed trusted: %+v %v", got, err)
		}
	}
	// A changed physical version cannot use the old proof even if mtime is restored.
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte("X"), 1); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	got, err := ReadLocalClaudeSourceVerifiedWithSessionSeed(context.Background(), source, cursor, proof, verificationKey(), "wrong")
	if err == nil || !got.Partial || len(got.Records) != 0 || got.Cursor.Offset != 0 {
		t.Fatalf("stale seed trusted: %+v %v", got, err)
	}
}
