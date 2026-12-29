package attributionnative

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Opt-in only: compares an independently built database against the frozen
// reference without emitting private row values or source paths.
func TestOfflineFrozenParity(t *testing.T) {
	if os.Getenv("CLOCKOLI_ACTIVITY_PARITY") != "1" {
		t.Skip("private offline inputs not requested")
	}
	home, e := os.UserHomeDir()
	if e != nil {
		t.Fatal("home lookup")
	}
	scratch := filepath.Join(home, ".hermes", "cache", "scratch")
	base := filepath.Join(scratch, "clockoli-gold-standard-v2")
	frozen := filepath.Join(scratch, "clockoli-automatic-replay", "activity.sqlite")
	config := Config{CutoffUTC: "2026-12-02T00:00:00Z",
		Corpus:      filepath.Join(base, "corrected-pipeline-v4", "segments.sqlite"),
		SourceIndex: filepath.Join(scratch, "clockoli-retrieval-benchmark", "index.sqlite"),
		Inventory:   filepath.Join(scratch, "clockoli-gold-standard", "investigator-a", "source-map.json"),
		HermesState: filepath.Join(home, ".hermes", "state.db"),
		IdentityKey: filepath.Join(scratch, "clockoli-gold-standard", "reference", "identity.key"),
		AliasKey:    filepath.Join(base, "benchmark-prep", "alias-key.bin"),
		Output:      filepath.Join(t.TempDir(), "activity.sqlite"),
	}
	// A live Codex JSONL may have grown after the frozen replay. Recover only
	// its byte-for-byte, line-aligned prefix whose digest is the pinned index
	// fingerprint; never substitute a different source or change selection.
	data, e := os.ReadFile(config.Inventory)
	if e != nil {
		t.Fatal("inventory read failed")
	}
	var inventory map[string]inventoryEntry
	if json.Unmarshal(data, &inventory) != nil {
		t.Fatal("inventory parse failed")
	}
	idx, e := readOnly(config.SourceIndex, true)
	if e != nil {
		t.Fatal("source index open failed")
	}
	rows, e := idx.Query("select source_id,source_fingerprint from sources where agent='codex'")
	if e != nil {
		t.Fatal("source index query failed")
	}
	changed := false
	for rows.Next() {
		var sid, fingerprint string
		if rows.Scan(&sid, &fingerprint) != nil {
			t.Fatal("source index scan failed")
		}
		item, ok := inventory[sid]
		if !ok || item.SourcePath == "" {
			continue
		}
		current, e := fileHash(item.SourcePath)
		if e != nil || current == fingerprint {
			continue
		}
		f, e := os.Open(item.SourcePath)
		if e != nil {
			t.Fatal("source open failed")
		}
		h := sha256.New()
		var n int64
		found := false
		reader := bufio.NewReader(f)
		for {
			line, readErr := reader.ReadBytes('\n')
			if readErr != nil && readErr != io.EOF {
				f.Close()
				t.Fatal("source read failed")
			}
			if len(line) > 0 {
				h.Write(line)
				n += int64(len(line))
			}
			if hex.EncodeToString(h.Sum(nil)) == fingerprint {
				found = true
				break
			}
			if readErr == io.EOF {
				break
			}
		}
		if !found {
			f.Close()
			t.Fatal("pinned source is not a current line prefix")
		}
		prefix := filepath.Join(t.TempDir(), "pinned.jsonl")
		f.Seek(0, io.SeekStart)
		out, e := os.OpenFile(prefix, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			f.Close()
			t.Fatal("prefix create failed")
		}
		_, e = io.CopyN(out, f, n)
		out.Close()
		f.Close()
		if e != nil {
			t.Fatal("prefix copy failed")
		}
		item.SourcePath = prefix
		inventory[sid] = item
		changed = true
	}
	if rows.Err() != nil {
		t.Fatal("index iteration failed")
	}
	rows.Close()
	idx.Close()
	if changed {
		encoded, _ := json.Marshal(inventory)
		config.Inventory = filepath.Join(t.TempDir(), "inventory.json")
		if os.WriteFile(config.Inventory, encoded, 0600) != nil {
			t.Fatal("pinned inventory write failed")
		}
	}
	got, e := Build(context.Background(), config)
	if e != nil {
		t.Fatalf("build failed: %T", e)
	}
	old, e := readOnly(frozen, true)
	if e != nil {
		t.Fatal("frozen open failed")
	}
	defer old.Close()
	fresh, e := readOnly(config.Output, true)
	if e != nil {
		t.Fatal("new open failed")
	}
	defer fresh.Close()
	var expected int
	if e = old.QueryRow("select count(*) from activities").Scan(&expected); e != nil {
		t.Fatal("frozen count failed")
	}
	if got.ActivityCount != expected {
		t.Fatalf("activity count mismatch got %d expected %d; counters %v", got.ActivityCount, expected, got.Counts)
	}
	for _, table := range []string{"activities", "activity_fts"} {
		order := "activity_alias"
		if table == "activities" {
			order = "event_alias"
		}
		a, e := old.Query("select * from " + table + " order by " + order)
		if e != nil {
			t.Fatal("frozen rows failed")
		}
		b, e := fresh.Query("select * from " + table + " order by " + order)
		if e != nil {
			a.Close()
			t.Fatal("new rows failed")
		}
		cols, _ := a.Columns()
		index := 0
		for a.Next() {
			index++
			if !b.Next() {
				t.Fatalf("%s missing row %d", table, index)
			}
			x := make([]any, len(cols))
			y := make([]any, len(cols))
			xp := make([]any, len(cols))
			yp := make([]any, len(cols))
			for j := range cols {
				xp[j] = &x[j]
				yp[j] = &y[j]
			}
			if e = a.Scan(xp...); e != nil {
				t.Fatal("frozen scan failed")
			}
			if e = b.Scan(yp...); e != nil {
				t.Fatal("new scan failed")
			}
			for j := range cols {
				if !sameSQLValue(x[j], y[j]) {
					t.Fatalf("%s row %d column %s mismatch", table, index, cols[j])
				}
			}
		}
		if b.Next() {
			t.Fatalf("%s extra rows", table)
		}
		if a.Err() != nil || b.Err() != nil {
			t.Fatalf("%s iteration failed", table)
		}
		a.Close()
		b.Close()
	}
}
func sameSQLValue(x, y any) bool {
	switch v := x.(type) {
	case nil:
		return y == nil
	case string:
		w, ok := y.(string)
		return ok && v == w
	case []byte:
		w, ok := y.([]byte)
		return ok && string(v) == string(w)
	case int64:
		w, ok := y.(int64)
		return ok && v == w
	case float64:
		w, ok := y.(float64)
		return ok && v == w
	}
	return false
}
