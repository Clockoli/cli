package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"testing"
)

func TestPinnedObserver(t *testing.T) {
	raw, err := os.ReadFile("../../pkg/ai/codex.go")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != pin {
		t.Fatal("review the parser and repeat control comparisons before repinning")
	}
	patched := instrument(bytes.Clone(raw))
	if !bytes.Equal(patched, instrument(bytes.Clone(raw))) {
		t.Fatal("non-deterministic output")
	}
	for _, needle := range []string{"observeDecoded(", "observeHeader(", "markPosition(", "json.Unmarshal(line, &logLine)"} {
		if bytes.Count(patched, []byte(needle)) != 1 {
			t.Fatalf("wrong anchor count for %q", needle)
		}
	}
	if !bytes.Contains(patched, []byte("state.trackUserMessage(logLine)\n\tobserveDecoded(")) {
		t.Fatal("observation point moved")
	}
	for name, body := range map[string][]byte{"codex.go": patched, "observer.go": observer, "driver.go": runner} {
		if _, err := parser.ParseFile(token.NewFileSet(), name, body, parser.AllErrors); err != nil {
			t.Fatal(err)
		}
	}
}
