package clockoli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

// No change marker grants authority. It can skip an idle wake, never
// admit a task for inference, retire a decision or authorize publication.
func (d *dailyRun) recordChanges(current, prior []collectionHarness) map[string]bool {
	if d.Pending == nil {
		d.Pending = map[string]bool{}
	}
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
		if h.Missing > 0 || old.Sources != h.Sources || old.State != h.State || h.Harness != "codex" && (h.Observations > 0 || h.UsageEvents > 0) {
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
