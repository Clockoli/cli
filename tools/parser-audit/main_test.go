package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestRegistryIsReviewed(t *testing.T) {
	dir := filepath.Join("..", "..", "pkg", "ai")
	b, err := os.ReadFile(filepath.Join(dir, "ai.go"))
	if err != nil {
		t.Fatal(err)
	}
	names, err := entries(b)
	if err != nil || len(names) != 46 {
		t.Fatal("inspect registry delta", len(names), err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	providers := map[string]bool{}
	for _, f := range files {
		base := filepath.Base(f)
		if strings.HasPrefix(base, "clockoli_") || strings.HasSuffix(base, "_test.go") {
			continue
		}
		data, e := os.ReadFile(f)
		if e != nil {
			t.Fatal(e)
		}
		if !generic.Match(data) {
			continue
		}
		for _, decl := range declaration.FindAllSubmatch(data, -1) {
			providers[string(decl[1])] = true
		}
	}
	n := 0
	for _, name := range names {
		if name != "Hermes" && providers[name] {
			n++
		}
	}
	if n != 22 || n != len(ai.GenericProviders()) {
		t.Fatal("review generic routes and grants", n)
	}
	// A registry change must not turn into an implicit opt-in.
	if _, e := entries([]byte("parsers := []Parser{\nmakeProvider(ctx, x), unexpected\n}")); e == nil {
		t.Fatal("silent omission")
	}
}
