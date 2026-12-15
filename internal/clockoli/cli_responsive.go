package clockoli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

// No change marker grants authority. It can skip an idle wake, never
// admit a task for inference, retire a decision or authorize publication.
func (d *dailyRun) recordChanges(current, prior []collectionHarness) map[string]bool {
	if d.Pending == nil {
		d.Pending = map[string]bool{}
	}
	// Old completion markers may cover a Claude reminder instead of
	// its instruction. Queue the ordinary passes on upgrade even when
	// the physical files have not advanced. Per-source proofs and
	// incremental case keys still decide which work needs processing.
	previousVersion := d.EvidenceVersion
	d.EvidenceVersion = 2
	previous := map[string]collectionHarness{}
	for _, h := range prior {
		previous[h.Harness] = h
	}
	changed := map[string]bool{}
	for _, h := range current {
		old := previous[h.Harness]
		if h.State == "unavailable" || h.Sources == 0 {
			delete(d.Pending, h.Harness)
			continue
		}
		if previousVersion < 2 && h.Harness == "claude" || previousVersion < 1 && h.Harness == "codex" || h.Missing > 0 || old.Sources != h.Sources || old.State != h.State || h.Harness != "codex" && (h.Observations > 0 || h.UsageEvents > 0) {
			d.Pending[h.Harness] = true
			changed[h.Harness] = true
		}
	}
	return changed
}
func (d *dailyRun) maintenanceDue() bool {
	return d.Maintenance <= 0 || d.Started < d.Maintenance || d.Started-d.Maintenance >= max(15*time.Minute, d.interval).Milliseconds()
}
func (d *dailyRun) planFast(retry bool, changed map[string]bool) (bool, bool) {
	elapsed := d.Started - d.ScheduledMatch
	due := d.ScheduledMatch <= 0 || elapsed < 0 || elapsed >= d.interval.Milliseconds()
	if retry && d.Reason == "bridge_pending" {
		return true, !due && d.Matching > 0 && d.ScheduledMatch <= d.Matching
	}
	if due && (len(d.Pending) > 0 || d.maintenanceDue() || d.Matching == 0) {
		return true, false
	}
	if len(changed) > 0 || (d.Recent && d.Pending["codex"]) {
		return true, true
	}
	return false, false
}
func catalogSignature(t clockolitime.TransportSnapshot) string {
	// Ignore the transport nonce. Include every matching-relevant field,
	// including descriptions excluded from record JSON and running identity.
	h := sha256.New()
	enc := json.NewEncoder(h)
	if enc.Encode([]any{t.Repository, t.Actors, t.Snapshot, t.Snapshot.PinnedTask(), t.RelationshipMetadata}) != nil {
		return ""
	}
	for _, r := range t.Snapshot.Records {
		if enc.Encode(r.Description) != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// launchd counts StartInterval from process exit. When bridge or matching
// work has already consumed most of a minute, close the gap before releasing
// the sync lock. This is local collection only. A new completion remains
// eligible for the next direct and semantic passes, never the old snapshot.
func (d *dailyRun) catchUpBusyWake(op *syncOperation, now time.Time, diag io.Writer) {
	if !op.responsive || op.Collected == 0 || now.UnixMilli()-op.Collected < 45000 {
		return
	}
	op.CatchupStarted = now.UnixMilli()
	window, err := automaticActivityWindow(d.root, now, "", "")
	if err != nil {
		d.Partial = true
		return
	}
	var buf bytes.Buffer
	var report collectionReport
	if runPersistentCollect([]string{"collect", "--activity-start-utc", window.Start.Format(time.RFC3339Nano), "--activity-end-utc", window.End.Format(time.RFC3339Nano)}, &buf, diag) != 0 ||
		json.Unmarshal(buf.Bytes(), &report) != nil || report.State != "complete" && report.State != "unavailable" && report.State != "partial" {
		d.Partial = true
		return
	}
	op.CatchupCollected = time.Now().UnixMilli()
	d.Buffered = d.recordChanges(report.Harnesses, d.Sources)
	d.Sources = report.Harnesses
	d.Partial = d.Partial || report.State != "complete"
	more := syncOperation{Started: op.CatchupStarted, Collected: op.CatchupCollected}
	more.completions(filepath.Join(d.root, "activity.sqlite"), op.Collected)
	if more.Fresh > 0 {
		d.Pending["codex"] = true
		d.Buffered["codex"] = true
	}
	d.Collection = op.CatchupCollected
}
