//go:build clockoli_real_eval && darwin

package clockoli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

// TestReviewedPlan defaults to validation only. The manifest binds every
// reviewed byte and the model. No collector, bridge or production DB is opened.
// The plan must contain only separately approved, minimized work evidence.
func TestReviewedPlan(t *testing.T) {
	dir := os.Getenv("FROZEN_PLAN")
	if dir == "" {
		t.Skip("no private plan")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	resolved, e := filepath.EvalSymlinks(dir)
	check(e)
	info, e := os.Stat(dir)
	check(e)
	if !filepath.IsAbs(dir) || resolved != dir || info.Mode().Perm()&0077 != 0 {
		t.Fatal("private directory required")
	}
	read := func(name, hash string) []byte {
		f := filepath.Join(dir, name)
		fi, err := os.Lstat(f)
		check(err)
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 || fi.Size() > 8<<20 {
			t.Fatal("unsafe plan input")
		}
		raw, err := os.ReadFile(f)
		check(err)
		if fmt.Sprintf("%x", sha256.Sum256(raw)) != hash {
			t.Fatal("review digest mismatch")
		}
		return raw
	}
	var plan struct {
		Name, Model, Executable, BinarySHA256 string
		Ceiling                               int64
		Wires                                 []string
	}
	digest := os.Getenv("FROZEN_SHA256")
	check(json.Unmarshal(read("manifest.json", digest), &plan))
	if len(plan.Wires) == 0 || plan.Ceiling <= 0 || plan.Name == "" || plan.Model == "" {
		t.Fatal("incomplete plan")
	}
	var batches [][]byte
	seen := map[string]bool{}
	for i, hash := range plan.Wires {
		raw := read(fmt.Sprintf("%03d.wire", i), hash)
		cases, err := attributionprovider.ValidateBatchWire(raw)
		check(err)
		if len(cases) > 128 {
			t.Fatal("oversized batch")
		}
		for _, item := range cases {
			if seen[item.ID] {
				t.Fatal("repeated case")
			}
			seen[item.ID] = true
		}
		batches = append(batches, raw)
	}
	t.Log("validated", len(seen), "cases in", len(batches), "calls")
	if os.Getenv("FROZEN_CONSENT") == "" {
		return
	}
	if os.Getenv("FROZEN_CONSENT") != "send-reviewed-"+plan.Name+"-"+digest {
		t.Fatal("specific approval required")
	}
	model, err := automaticCodexModel()
	check(err)
	binary, err := runPreparationHash(plan.Executable)
	check(err)
	if binary != plan.BinarySHA256 || model != plan.Model {
		t.Fatal("provider changed since review")
	}
	out := filepath.Join(dir, "results")
	check(os.Mkdir(out, 0700))
	db, err := sql.Open("sqlite", filepath.Join(out, "evaluation.sqlite"))
	check(err)
	defer db.Close()
	_, err = db.Exec("CREATE TABLE calls (ordinal INTEGER PRIMARY KEY, wire TEXT UNIQUE, result BLOB)")
	check(err)
	p := attributionprovider.Provider{Executable: plan.Executable, Model: plan.Model}
	var used int64
	for i, wire := range batches {
		if used >= plan.Ceiling {
			t.Fatal("planning limit reached")
		}
		_, err = db.Exec("INSERT INTO calls(ordinal,wire) VALUES(?,?)", i, plan.Wires[i])
		check(err)
		result, err := p.RunBatch(context.Background(), attributionprovider.BatchRequest{Prompt: wire, Consent: true, Timeout: 2 * time.Minute})
		check(err)
		// RunBatch validates selections, exact case coverage and abstentions via
		// DecodeBatchResponse. Store accepted IDs and native counters locally only.
		raw, err := json.Marshal(result)
		check(err)
		_, err = db.Exec("UPDATE calls SET result=? WHERE ordinal=?", raw, i)
		check(err)
		used += result.InputTokens + result.OutputTokens
	}
	t.Log("total tokens", used)
}
