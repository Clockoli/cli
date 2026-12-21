package attributioncorpus

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// A live Codex JSONL can append after the frozen index. For offline parity,
// recover only a byte-identical, line-aligned pinned prefix into private temp.
func pinHistoricalSources(t *testing.T, c *Config) {
	t.Helper()
	raw, e := os.ReadFile(c.Inventory)
	if e != nil {
		t.Fatal(e)
	}
	var inventory map[string]inventoryRow
	if e = json.Unmarshal(raw, &inventory); e != nil {
		t.Fatal(e)
	}
	idx, e := openReadOnly(c.SourceIndex, true)
	if e != nil {
		t.Fatal(e)
	}
	defer idx.Close()
	rows, e := idx.Query("select source_id,source_fingerprint from sources where agent='codex'")
	if e != nil {
		t.Fatal(e)
	}
	changed := 0
	for rows.Next() {
		var sid, fp string
		if e = rows.Scan(&sid, &fp); e != nil {
			t.Fatal(e)
		}
		entry, ok := inventory[sid]
		if !ok || entry.SourcePath == "" {
			continue
		}
		digest, e := fileDigest(entry.SourcePath)
		if e != nil || digest == fp {
			continue
		}
		f, e := os.Open(entry.SourcePath)
		if e != nil {
			t.Fatal(e)
		}
		h := sha256.New()
		r := bufio.NewReader(f)
		var length int64
		found := false
		for {
			line, readErr := r.ReadBytes('\n')
			if len(line) > 0 {
				h.Write(line)
				length += int64(len(line))
				if hex.EncodeToString(h.Sum(nil)) == fp {
					found = true
					break
				}
			}
			if readErr != nil {
				if readErr != io.EOF {
					t.Fatal(readErr)
				}
				break
			}
		}
		if !found {
			f.Close()
			t.Fatal("pinned Codex source not recoverable as exact line prefix")
		}
		if _, e = f.Seek(0, io.SeekStart); e != nil {
			t.Fatal(e)
		}
		name := filepath.Join(t.TempDir(), "pinned.jsonl")
		out, e := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			t.Fatal(e)
		}
		_, e = io.CopyN(out, f, length)
		closeErr := out.Close()
		f.Close()
		if e != nil || closeErr != nil {
			t.Fatal("pin copy failed")
		}
		entry.SourcePath = name
		inventory[sid] = entry
		changed++
	}
	if e = rows.Err(); e != nil {
		t.Fatal(e)
	}
	rows.Close()
	if changed > 0 {
		data, e := json.Marshal(inventory)
		if e != nil {
			t.Fatal(e)
		}
		name := filepath.Join(t.TempDir(), "inventory.json")
		if e = os.WriteFile(name, data, 0600); e != nil {
			t.Fatal(e)
		}
		c.Inventory = name
	}
	t.Logf("byte-identical historical source prefixes recovered: %d", changed)
}
