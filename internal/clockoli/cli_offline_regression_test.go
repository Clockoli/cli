package clockoli

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	store "github.com/Clockoli/cli/internal/activitystore"
	parity "github.com/Clockoli/cli/internal/attributionparity"
)

// Also runs unchanged against the baseline. Only use sealed, checkpointed
// copies. Never open the supplied ledger for writing. Print hashes only.
func frozenLedger(t *testing.T, inspect ...func(*sql.DB)) (*store.Store, string) {
	t.Helper()
	dir := os.Getenv("CLOCKOLI_FROZEN_REPLAY")
	if dir == "" {
		t.Skip("optional frozen ledger")
	}
	home, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"activity.sqlite", "identity.key"} {
		from, e := os.Open(filepath.Join(dir, name))
		if e != nil {
			t.Fatal("missing frozen input")
		}
		defer from.Close()
		to, e := os.OpenFile(filepath.Join(home, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			t.Fatal("copy")
		}
		_, e = io.Copy(to, from)
		if to.Close() != nil || e != nil {
			t.Fatal("copy")
		}
	}
	s, e := store.Open(t.Context(), store.Options{ConfigDir: home})
	if e != nil {
		t.Fatal("ledger")
	}
	t.Cleanup(func() { s.Close() })
	db, e := sql.Open("sqlite", "file:"+filepath.Join(home, "activity.sqlite")+"?mode=ro")
	if e != nil {
		t.Fatal("read")
	}
	t.Cleanup(func() { db.Close() })
	for _, fn := range inspect {
		fn(db)
	}
	var id string
	if db.QueryRow("SELECT id FROM time_scopes ORDER BY id LIMIT 1").Scan(&id) != nil {
		t.Fatal("missing scope")
	}
	return s, id
}

func frozenDigest(t *testing.T, s *store.Store, id string) [32]byte {
	t.Helper()
	end, e := time.Parse(time.RFC3339, os.Getenv("CLOCKOLI_REPORT_END"))
	if e != nil {
		t.Fatal("missing reporting boundary")
	}
	start := time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -6)
	report, e := s.TimeReport(t.Context(), start.UnixMilli(), end.UnixMilli())
	if e != nil {
		t.Fatal("report")
	}
	work, e := s.WorkSamples(t.Context(), id, start.UnixMilli(), end.UnixMilli())
	if e != nil || len(work) == 0 {
		t.Fatal("missing calendar samples")
	}
	// A second provider and catalog necessarily change the global source,
	// queue and scope counters. Compare all work, human totals, confirmed
	// observation counts, and each original calendar operation and task.
	t.Logf("global sources grouped=%d scopes=%d ranges=%d", len(report.SourceOutcomes), report.ScopeCount, report.PendingRanges)
	data, e := json.Marshal([]any{report.AIWork, report.HumanTimeMS, report.Harnesses, work})
	if e != nil {
		t.Fatal("encoding")
	}
	t.Logf("calendar inputs=%d", len(work))
	return sha256.Sum256(data)
}
func TestFrozenOfflineReplay(t *testing.T) {
	s, id := frozenLedger(t)
	t.Logf("report + samples %x", frozenDigest(t, s, id))
	dir := os.Getenv("CLOCKOLI_FROZEN_REPLAY")
	file := func(n string) string { return filepath.Join(dir, n) }
	out := filepath.Join(t.TempDir(), "out")
	in := parity.Inputs{ActivityDB: file("retrieval.sqlite"), Manifest: file("manifest.json"), Graph: file("graph.json"), CohortStartUTC: os.Getenv("CLOCKOLI_COHORT_START"), CutoffUTC: os.Getenv("CLOCKOLI_COHORT_END"), Policy: parity.GeneralLexicalPolicy}
	if e := parity.Run(in, out); e != nil {
		t.Fatal("historical replay", e)
	}
	for _, n := range []string{"retrieval-frozen-v2.json", "provider-input-draft-v4.json", "preflight-trace-v4.json"} {
		raw, e := os.ReadFile(filepath.Join(out, n))
		var doc map[string]any
		if e != nil || json.Unmarshal(raw, &doc) != nil {
			t.Fatal("artifact")
		}
		delete(doc, "build_seconds")
		delete(doc, "peak_rss_bytes")
		// This checksum includes those two nondeterministic fields. The
		// normalized retrieval itself is compared independently above.
		delete(doc, "retrieval_sha256")
		if cases, ok := doc["cases"].([]any); ok {
			t.Logf("pending=%d", len(cases))
		}
		body, e := json.Marshal(doc)
		if e != nil {
			t.Fatal("artifact")
		}
		t.Logf("%s %x", n, sha256.Sum256(body))
	}
}
