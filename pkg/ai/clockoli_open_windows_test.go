package ai

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Rewrites are intentionally immediate. A sleep in the test would hide
// colliding Windows change timestamps. Alter an already checkpointed block.
func TestWindowsNoStaleProofAcrossRapidRestoredWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	data := bytes.Repeat([]byte("{\"n\":1}\n"), 128)
	for i := 0; i < 12; i++ {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		cur := ClockoliJSONLCursor{Offset: int64(len(data)), SourceSize: int64(len(data)), PrefixSHA256: hex.EncodeToString(digest[:])}
		proof := verifiedPrefix(t, path, cur, 256)
		data[5+8*i] = '2'
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		_, done, err := VerifyClockoliJSONLPrefixChunk(t.Context(), path, cur, proof, verificationKey(), 256)
		if done || !errors.Is(err, ErrClockoliJSONLVerificationStale) {
			t.Fatalf("iteration %d stale=%v done=%v", i, err, done)
		}
	}
}
