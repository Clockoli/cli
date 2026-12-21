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
	uri := (&url.URL{Scheme: "file", Path: sqliteURIPath(filepath.Join(root, "activity.sqlite")), RawQuery: "mode=ro"}).String()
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
	if operation != nil && operation.responsive && !operation.Direct {
		// An interrupted index rebuild may have left the native operation
		// and original publication but no materialized decision. Prioritize
		// only the ordinary replay of that source, after fresh completions.
		// These hints must never select a task or skip a source check.
		rows, e := tx.QueryContext(ctx, `SELECT DISTINCT i.source_id FROM instruction_spans i
          JOIN sources s ON s.source_id=i.source_id AND s.generation=i.generation
          WHERE s.harness='codex' AND s.status='complete' AND i.basis IN ('native-turn','event-turn')
          AND EXISTS (SELECT 1 FROM reconciliation_publications p WHERE p.source_id=i.source_id
            AND p.evidence_id=i.evidence_id AND p.retired=0 AND p.row_count>0)
          AND NOT EXISTS (SELECT 1 FROM reconciliation_decisions d WHERE d.evidence_id=i.evidence_id AND d.source_id=i.source_id)
          ORDER BY i.source_id LIMIT 32`)
		if e != nil {
			return nil, 0, e
		}
		operation.repair = map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, 0, err
			}
			operation.repair[id] = true
		}
		if e := rows.Err(); e != nil {
			rows.Close()
			return nil, 0, e
		}
		rows.Close()
	}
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
	priority := map[string]int64{}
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
		if err != nil || !info.Mode().IsRegular() {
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
		if operation != nil && (operation.Fresh > 0 || len(operation.repair) > 0) {
			id, e := p.store.SourceID("codex", "jsonl", path)
			if e == nil && operation.fresh[id] > 0 {
				priority[path] = operation.fresh[id]
			} else if e == nil && operation.repair[id] {
				priority[path] = operation.Collected + 1
			}
		}
		if operation != nil && operation.Direct && len(operation.fresh) > 0 && priority[path] == 0 {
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
	recent := recentCodexPeers(p.root, sources, modified, time.Now())
	if len(priority) > 0 {
		var first []ai.LocalActivitySource
		for _, src := range sources {
			if priority[src.Path] > 0 {
				first = append(first, src)
			}
		}
		sort.SliceStable(first, func(i, j int) bool { return priority[first[i].Path] < priority[first[j].Path] })
		for _, src := range recent {
			if priority[src.Path] == 0 {
				first = append(first, src)
			}
		}
		recent = first[:min(len(first), 4)]
		operation.Missed += len(priority)
	}
	if operation != nil && operation.responsive && operation.Direct && len(priority) == 0 {
		// A catch-up wake can examine changed, recent peers. Never
		// rotate through older history on a deterministic-only pass.
		deferred += len(sources) - len(recent)
		sources = append([]ai.LocalActivitySource(nil), recent...)
	}
	for attempt := 0; len(sources) > 0 && attempt < maxAttempts && time.Now().Before(deadline); attempt++ {
		// Advance only the attempted source. A provider stop must leave
		// other changed peers eligible ahead of the older rotation.
		var source ai.LocalActivitySource
		if attempt < len(recent) {
			source = recent[attempt]
			if !takeRecentSlot(p.root, source.Path, modified[source.Path]) && priority[source.Path] == 0 {
				return automaticIdleDeferredSyncReport(out, len(sources)+deferred, "source_selection_changed")
			}
			for i, candidate := range sources {
				if candidate.Path == source.Path {
					sources = append(sources[:i], sources[i+1:]...)
					break
				}
			}
		} else {
			rotated, err := automaticMapSingleCodexRotation(p.root, sources)
			if err != nil {
				return automaticIdleDeferredSyncReport(out, len(sources)+deferred, "source_selection_changed")
			}
			source, sources = rotated[0], rotated[1:]
		}
		if operation != nil && (operation.Selected == 0 || priority[source.Path] > 0) {
			operation.Selected = time.Now().UnixMilli()
		}
		if operation != nil && operation.responsive {
			// Only the attempted slot was consumed. Leave any unattempted
			// recent peer queued, even when the first was a fresh completion.
			operation.moreRecent = attempt+1 < len(recent)
		}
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
		if priority[source.Path] > 0 && decodeErr == nil && (report.State == "complete" || report.Published > 0 || report.Calls != nil && *report.Calls > 0 || report.Reason == "sources_deferred_retryable" && report.Deferred != nil && *report.Deferred == deferred+len(sources)) {
			operation.Missed--
		}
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

// Schedule a bounded share of a pass for newly changed peers. Prefer
// sources that have waited across a provider stop over a second append
// to the busiest source. Equal positions keep the newest-first order.
// These markers are scheduling hints only, never evidence of completion.
func recentCodexPeers(root string, sources []ai.LocalActivitySource, modified map[string]int64, now time.Time) []ai.LocalActivitySource {
	const limit = 4
	if automaticMapRoot(root) != nil {
		return nil
	}
	cutoff := now.Add(-24 * time.Hour).UnixNano()
	last := map[string]int64{}
	var peers []ai.LocalActivitySource
	for _, source := range sources {
		mtime := modified[source.Path]
		if mtime < cutoff {
			break
		}
		var position automaticCodexPosition
		if automaticMapLoad(automaticMapStatePath(root, "codex-recent-slot-actions-v1\x00"+source.Path), &position) != nil || mtime <= position.LastModTimeNS {
			continue
		}
		last[source.Path] = position.LastModTimeNS
		peers = append(peers, source)
	}
	sort.SliceStable(peers, func(i, j int) bool { return last[peers[i].Path] < last[peers[j].Path] })
	return peers[:min(len(peers), limit)]
}

// A recent arrival gets one early attempt per physical revision. The regular
// rotation keeps its own position when this attempt consumes the pass.
func takeRecentSlot(root, source string, mtime int64) bool {
	if mtime <= 0 || automaticMapRoot(root) != nil {
		return false
	}
	path := automaticMapStatePath(root, "codex-recent-slot-actions-v1\x00"+source)
	var last automaticCodexPosition
	if automaticMapLoad(path, &last) != nil || mtime <= last.LastModTimeNS {
		return false
	}
	return automaticMapSave(root, path, automaticCodexPosition{LastModTimeNS: mtime}) == nil
}
