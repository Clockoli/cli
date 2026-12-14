package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

// automaticWindowSourceSchedule only narrows a previously physically verified
// collector inventory. A no-window source is deferred, NOT matching-complete:
// its old observations and pending historical reconciliation remain durable.
// The caller must count deferred sources as partial and must not pass the
// original allowed inventory to the empty-source completion path.
func automaticWindowSourceSchedule(ctx context.Context, progress *automaticProgress, allowed map[string]bool, startUTC, endUTC string) (map[string]bool, int, error) {
	start, startErr := time.Parse(time.RFC3339Nano, startUTC)
	end, endErr := time.Parse(time.RFC3339Nano, endUTC)
	if startErr != nil || endErr != nil || start.Location() != time.UTC || end.Location() != time.UTC || !start.Before(end) || progress == nil || progress.store == nil {
		return nil, 0, errors.New("invalid source scheduling window")
	}
	root := filepath.Dir(progress.root)
	uri := (&url.URL{Scheme: "file", Path: filepath.Join(root, "activity.sqlite"), RawQuery: "mode=ro"}).String()
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	eligible := make(map[string]bool, len(allowed))
	deferred := 0
	for key, enabled := range allowed {
		if !enabled {
			continue
		}
		parts := strings.SplitN(key, "\x00", 2)
		if len(parts) != 2 || parts[1] == "" {
			return nil, 0, errors.New("invalid source scheduling key")
		}
		harness, path := parts[0], parts[1]
		if harness != "codex" && harness != "claude" && harness != "opencode" {
			// A sealed Hermes session cannot be bound to its live collector source.
			// Keep it in the ordinary mapper rather than asserting no evidence.
			eligible[key] = true
			continue
		}
		if progress.sourceInputs[key] == "" {
			return nil, 0, errors.New("unverified source scheduling input")
		}
		typ := "jsonl"
		if harness == "opencode" {
			typ = "sqlite"
		}
		id, e := progress.store.SourceID(harness, typ, path)
		if e != nil {
			return nil, 0, e
		}
		var cursor activitystore.CursorState
		e = tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, id).Scan(&cursor.Generation, &cursor.Offset, &cursor.Fingerprint, &cursor.Status, &cursor.SourceSize, &cursor.SourceIdentity)
		if e != nil || cursor.Status != "complete" {
			return nil, 0, errors.New("source scheduling cursor changed")
		}
		var present int
		e = tx.QueryRowContext(ctx, `SELECT 1 FROM observations WHERE source_id=? AND role='user' AND timestamp_ms>=? AND timestamp_ms<? LIMIT 1`, id, start.UnixMilli(), end.UnixMilli()).Scan(&present)
		if e == sql.ErrNoRows {
			deferred++
			continue
		}
		if e != nil {
			return nil, 0, e
		}
		eligible[key] = true
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	return eligible, deferred, nil
}

// Work on independently verified sources in rotation order. A later failure
// cannot erase earlier completion markers. Never retry an uncertain invocation.
func automaticCodexPasses(out io.Writer, eligible map[string]bool, p *automaticProgress, deferred int, run func(string, int, io.Writer) int) int {
	const maxAttempts = 32
	deadline := time.Now().Add(2 * time.Minute)
	sources := make([]ai.LocalActivitySource, 0, len(eligible))
	modified := map[string]int64{}
	for key := range eligible {
		path := strings.TrimPrefix(key, "codex\x00")
		finished, err := p.done(attributionsource.Entry{Agent: "codex", SourcePath: path})
		if err != nil {
			return automaticIdleDeferredSyncReport(out, -1, "matching_progress_unavailable")
		}
		if finished {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > automaticNativeMappingSourceLimit {
			deferred++
			continue
		}
		source := ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}
		// Child histories can contain copied user messages. They are not
		// independent instructions. The native mapping still verifies lineage.
		if meta, err := ai.ReadLocalCodexContext(context.Background(), source); err == nil && meta.Delegated {
			deferred++
			continue
		}
		modified[path] = info.ModTime().UnixNano()
		sources = append(sources, source)
	}
	sort.Slice(sources, func(i, j int) bool {
		a, b := sources[i].Path, sources[j].Path
		if modified[a] == modified[b] {
			return a < b
		}
		return modified[a] > modified[b]
	})
	for attempt := 0; len(sources) > 0 && attempt < maxAttempts && time.Now().Before(deadline); attempt++ {
		// Spend at most one slot on a newly changed source before resuming
		// the durable rotation. A busy file must not reset the backlog cursor.
		rotated := sources
		var err error
		if attempt != 0 || !takeRecentSlot(p.root, modified[sources[0].Path]) {
			rotated, err = automaticMapSingleCodexRotation(p.root, sources)
		}
		if err != nil {
			return automaticIdleDeferredSyncReport(out, len(sources)+deferred, "source_selection_changed")
		}
		source := rotated[0]
		sources = rotated[1:]
		var result bytes.Buffer
		code := run("codex\x00"+source.Path, deferred+len(sources), &result)
		var report struct {
			State     string `json:"state"`
			Reason    string `json:"reason"`
			Cases     int    `json:"provider_cases"`
			Deferred  *int   `json:"deferred_sources"`
			Calls     *int   `json:"provider_calls"`
			Published int    `json:"published_decisions"`
		}
		decodeErr := json.Unmarshal(result.Bytes(), &report)
		if decodeErr == nil && report.State == "partial" && report.Reason == "source_preparation_incomplete" && report.Calls != nil && *report.Calls == 0 && report.Cases == 0 && report.Published == 0 {
			deferred++
			continue
		}
		if decodeErr != nil || report.Calls == nil || *report.Calls != 0 || report.Cases != 0 || report.Published != 0 || report.State != "partial" || report.Reason != "sources_deferred_retryable" {
			_, _ = out.Write(result.Bytes())
			return code
		}
		if report.Deferred == nil || *report.Deferred > deferred+len(sources) {
			deferred++
		}
	}
	if len(sources)+deferred > 0 {
		return automaticIdleDeferredSyncReport(out, len(sources)+deferred, "sources_deferred_retryable")
	}
	return attributionRunReport(out, "complete", 0, "", 0, 0)
}

// A recent arrival gets one early attempt per physical revision. The regular
// rotation keeps its own position when this attempt consumes the pass.
func takeRecentSlot(root string, mtime int64) bool {
	if mtime <= 0 || automaticMapRoot(root) != nil {
		return false
	}
	path := automaticMapStatePath(root, "codex-recent-slot")
	var last automaticCodexPosition
	if automaticMapLoad(path, &last) != nil || mtime <= last.LastModTimeNS {
		return false
	}
	return automaticMapSave(root, path, automaticCodexPosition{LastModTimeNS: mtime}) == nil
}
