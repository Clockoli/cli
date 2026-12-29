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

func TestClaudeVerifiedKnownEmptySeedSkipsPrefixAndKeepsLineage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	first := []byte(`{"type":"progress","sessionId":"lineage"}` + "\n")
	implicit := []byte(`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"id":"m","role":"assistant"}}` + "\n")
	if err := os.WriteFile(path, append(append([]byte{}, first...), implicit...), 0600); err != nil {
		t.Fatal(err)
	}
	source := LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	initial, err := ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(context.Background(), source, ClockoliJSONLCursor{}, verifiedPrefix(t, path, ClockoliJSONLCursor{}, 1024), verificationKey(), "", int64(len(first)))
	if !errors.Is(err, ErrClockoliJSONLBudget) || !initial.Partial || initial.Cursor.Offset != int64(len(first)) || len(initial.Records) != 0 || !initial.SessionSeedKnown || initial.SessionSeed != "lineage" {
		t.Fatalf("metadata partial: %+v %v", initial, err)
	}
	raw, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" || strings.Contains(string(raw), "lineage") {
		t.Fatalf("seed serialized: %s", raw)
	}
	proof := verifiedPrefix(t, path, initial.Cursor, 1024)
	resumed, err := ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget(context.Background(), source, initial.Cursor, proof, verificationKey(), initial.SessionSeed, initial.SessionSeedKnown, 1024)
	if err != nil || resumed.Partial || len(resumed.Records) != 1 || resumed.Records[0].SessionID != "lineage" || !resumed.SessionSeedKnown || resumed.SessionSeed != "lineage" {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
}

func TestClaudeRejectedLineDoesNotAdvanceContinuationSeed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	first := `{"type":"progress","sessionId":"accepted"}` + "\n"
	tooMany := `{"type":"user","sessionId":"rejected","timestamp":"2026-01-01T00:00:00Z","usage":{"input_tokens":1},"message":{"role":"user"}}` + "\n"
	if err := os.WriteFile(path, []byte(first+tooMany), 0600); err != nil {
		t.Fatal(err)
	}
	source := LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	budget := clockoliJSONLBudget{Records: 1, Bytes: 1024}
	reader := func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithBudgetAndLineLimit(ctx, path, cursor, onLine, budget, maxClaudeTranscriptLineSize)
	}
	got, err := readLocalClaudeSourceWithReaderAndBudget(context.Background(), source, ClockoliJSONLCursor{}, reader, budget)
	if !errors.Is(err, ErrClockoliJSONLBudget) || !got.Partial || got.Cursor.Offset != int64(len(first)) || got.SessionSeed != "accepted" || !got.SessionSeedKnown || len(got.Records) != 0 {
		t.Fatalf("rejected line changed lineage: %+v %v", got, err)
	}
}

func TestClaudeVerifiedActualKnownEmptyLineage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	first := []byte(`{"type":"progress"}` + "\n")
	second := []byte(`{"type":"progress","sessionId":"later"}` + "\n")
	third := []byte(`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"id":"m","role":"assistant"}}` + "\n")
	if err := os.WriteFile(path, append(append(append([]byte{}, first...), second...), third...), 0600); err != nil {
		t.Fatal(err)
	}
	source := LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	initial, err := ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(context.Background(), source, ClockoliJSONLCursor{}, verifiedPrefix(t, path, ClockoliJSONLCursor{}, 128), verificationKey(), "", int64(len(first)))
	if !errors.Is(err, ErrClockoliJSONLBudget) || initial.Cursor.Offset != int64(len(first)) || !initial.SessionSeedKnown || initial.SessionSeed != "" || len(initial.Records) != 0 {
		t.Fatalf("empty lineage: %+v %v", initial, err)
	}
	proof := verifiedPrefix(t, path, initial.Cursor, 128)
	resumed, err := ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget(context.Background(), source, initial.Cursor, proof, verificationKey(), initial.SessionSeed, initial.SessionSeedKnown, 1024)
	if err != nil || len(resumed.Records) != 1 || resumed.Records[0].SessionID != "later" || resumed.SessionSeed != "later" {
		t.Fatalf("explicit then implicit: %+v %v", resumed, err)
	}
}

func TestClaudeKnownEmptySeedRequiresProofAndPreservesStrictUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	// A previously authenticated but unparseable prefix distinguishes a known
	// empty seed from the unknown seed's mandatory strict reconstruction.
	first := []byte("not-json\n")
	appended := []byte(`{"type":"progress","sessionId":"later"}` + "\n")
	if err := os.WriteFile(path, append(append([]byte{}, first...), appended...), 0600); err != nil {
		t.Fatal(err)
	}
	source := LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	cursor := ClockoliJSONLCursor{Offset: int64(len(first)), SourceSize: int64(len(first))}
	// The cursor digest is derived from the actual fixture, not invented state.
	sum := sha256.Sum256(first)
	cursor.PrefixSHA256 = hex.EncodeToString(sum[:])
	proof := verifiedPrefix(t, path, cursor, 32)
	known, err := ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget(context.Background(), source, cursor, proof, verificationKey(), "", true, 1024)
	if err != nil || known.SessionSeed != "later" || !known.SessionSeedKnown || known.Cursor.Offset <= cursor.Offset {
		t.Fatalf("known empty: %+v %v", known, err)
	}
	unknown, err := ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget(context.Background(), source, cursor, proof, verificationKey(), "", false, 1024)
	if err == nil || !unknown.Partial || unknown.Cursor.Offset != 0 {
		t.Fatalf("unknown skipped prefix: %+v %v", unknown, err)
	}
	unproven, err := ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget(context.Background(), source, cursor, ClockoliJSONLVerification{}, verificationKey(), "", true, 1024)
	if err == nil || !unproven.Partial || unproven.Cursor.Offset != 0 {
		t.Fatalf("unproven seed: %+v %v", unproven, err)
	}
}
