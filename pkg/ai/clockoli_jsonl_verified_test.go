package ai

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClockoliJSONLCheckpointNeverSerializesSourceTail(t *testing.T) {
	marker := "SENSITIVE_PROMPT_RESPONSE_27QmVx"
	data := []byte(strings.Repeat("a", 64) + marker + "\n")
	path := filepath.Join(t.TempDir(), "private.jsonl")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	cursor := ClockoliJSONLCursor{Offset: int64(len(data)), SourceSize: int64(len(data)), PrefixSHA256: hex.EncodeToString(sum[:])}
	var state ClockoliJSONLVerification
	for i := 0; i < len(data); i += 7 {
		var err error
		state, _, err = VerifyClockoliJSONLPrefixChunk(context.Background(), path, cursor, state, verificationKey(), 7)
		if err != nil {
			t.Fatal(err)
		}
		assertSafeCheckpoint(t, state, marker)
	}
}

func assertSafeCheckpoint(t *testing.T, state ClockoliJSONLVerification, marker string) {
	t.Helper()
	serialized, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, sensitive := range []string{marker, hex.EncodeToString([]byte(marker)), base64.StdEncoding.EncodeToString([]byte(marker))} {
		if strings.Contains(string(serialized), sensitive) {
			t.Fatal("checkpoint contains source content")
		}
	}
	raw, err := hex.DecodeString(state.HashState)
	if err != nil || len(raw) < 72 {
		t.Fatal("invalid state")
	}
	for _, b := range raw[len(raw)-72 : len(raw)-8] {
		if b != 0 {
			t.Fatal("hash checkpoint contains buffered source bytes")
		}
	}
}

func TestClockoliJSONLPrefixVerificationChunks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	// Sparse physical size exceeds 1 GiB without a giant fixture. The committed
	// prefix is short; the verifier must charge only bytes actually examined.
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	data := []byte("{\"n\":1}\n{\"n\":2}\n")
	if _, e = f.Write(data); e != nil {
		t.Fatal(e)
	}
	if e = f.Truncate(1<<30 + 1); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(data)
	cursor := ClockoliJSONLCursor{Offset: int64(len(data)), SourceSize: int64(len(data)), PrefixSHA256: hex.EncodeToString(sum[:])}
	key := []byte("synthetic-test-key-not-a-credential")
	var state ClockoliJSONLVerification
	var done bool
	for i := 0; i < 10; i++ {
		state, done, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, cursor, state, key, 5)
		if e != nil {
			t.Fatal(e)
		}
		if done {
			break
		}
	}
	if !done || state.Offset != cursor.Offset {
		t.Fatalf("not verified: %+v", state)
	}
	// Even a correctly authenticated non-aligned SHA buffer is forbidden.
	badBuffer := state
	buffer, decodeErr := hex.DecodeString(badBuffer.HashState)
	if decodeErr != nil {
		t.Fatal(decodeErr)
	}
	buffer[len(buffer)-72] = 'X'
	badBuffer.HashState = hex.EncodeToString(buffer)
	badBuffer.MAC = clockoliVerificationMAC(badBuffer, key)
	if _, _, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, cursor, badBuffer, key, 5); e == nil {
		t.Fatal("accepted authenticated source bytes in SHA buffer")
	}
	// Any corruption in a trusted checkpoint must fail closed.
	bad := state
	bad.HashState = "corrupt"
	if _, _, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, cursor, bad, key, 5); e == nil {
		t.Fatal("accepted corrupt state")
	}
	f, e = os.OpenFile(path, os.O_WRONLY, 0)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteAt([]byte("9"), 5); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	if _, _, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, cursor, state, key, 5); e == nil {
		t.Fatal("accepted changed prefix")
	}
	state = ClockoliJSONLVerification{}
	for i := 0; i < 10; i++ {
		state, _, e = VerifyClockoliJSONLPrefixChunk(context.Background(), path, cursor, state, key, 5)
		if e != nil {
			break
		}
	}
	if !errors.Is(e, ErrClockoliJSONLPrefixMismatch) {
		t.Fatalf("missing explicit mismatch: %v", e)
	}
}
