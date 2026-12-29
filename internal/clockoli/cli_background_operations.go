package clockoli

import (
	"database/sql"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/attributionprovider"
	_ "modernc.org/sqlite"
)

// The automatic command holds the sync lock and processes groups serially.
// Keep only numeric timings and wire digests in the private operations log.
// No prompts, native paths, task ids or usage from development are recorded.
type syncOperation struct {
	CatchupStarted                                                                 int64 `json:",omitempty"`
	CatchupCollected                                                               int64 `json:",omitempty"`
	Direct                                                                         bool  `json:",omitempty"`
	responsive, moreRecent                                                         bool
	EarlyPublication                                                               int64 `json:",omitempty"`
	Started, Collected, Bridge, Selected, Eligible, Persisted, Published, Finished int64
	Fresh, Missed, Growing, Prepared                                               int
	DecisionsSaved, ResourcesDeferred, GitRecordsWritten                           int    `json:",omitempty"`
	Warnings                                                                       string `json:",omitempty"`
	Calls                                                                          []syncCall
	fresh                                                                          map[string]int64
	repair                                                                         map[string]bool
}
type syncCall struct {
	Start, End                           int64
	Wire                                 string
	Bytes, Submitted, Resolved, Assigned int
	Input, Output                        int64
	Cached                               *int64
}

var operation *syncOperation

// Recent completions are scheduling hints only. Neither the source gate
// nor the classifier consults this set to create or assign an instruction.
func (op *syncOperation) completions(path string, since int64) {
	op.fresh = map[string]int64{}
	if since <= 0 {
		return
	}
	db, e := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: sqliteURIPath(path), RawQuery: "mode=ro"}).String())
	if e != nil {
		return
	}
	defer db.Close()
	rows, e := db.Query(`SELECT o.source_id,o.timestamp_ms FROM observations o INDEXED BY idx_observations_time
 JOIN sources s ON s.source_id=o.source_id WHERE o.timestamp_ms>=? AND o.timestamp_ms<=?
 AND s.harness='codex' AND o.kind='turn_completed' ORDER BY o.timestamp_ms DESC LIMIT 256`, max(since, op.Started-int64(24*time.Hour/time.Millisecond)), op.Collected)
	if e != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var at int64
		if rows.Scan(&id, &at) != nil {
			return
		}
		op.fresh[id] = max(at, op.fresh[id])
	}
	op.Fresh = len(op.fresh)
}

func (op *syncOperation) save(root string) error {
	dir := filepath.Join(root, "operations")
	if e := privatefs.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		return e
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || privatefs.Perm(dir, info) != 0700 {
		return os.ErrPermission
	}
	stamp := time.UnixMilli(op.Started).Format("2006-01-02")
	path := filepath.Join(dir, stamp+"-"+strconv.FormatInt(op.Started, 10)+".json")
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	err := json.NewEncoder(f).Encode(op)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

type dailyOperations struct {
	Date                                                                         string
	Wakes, Collections, Matches, Publications                                    int
	CollectionMS, MatchingMS, ProviderMS                                         int64
	ProviderCalls, IncompleteCalls, RepeatedWires, Submitted, Resolved, Assigned int
	InputTokens, CachedInputTokens, OutputTokens                                 int64
	UnknownCacheCalls, WireBytes, FixedPreambleBytesPerCall                      int
	Incomplete                                                                   bool
}

func readOperations(root string, now time.Time) dailyOperations {
	d := dailyOperations{Date: now.Format("2006-01-02"), FixedPreambleBytesPerCall: len(attributionprovider.BatchPreamble)}
	dir := filepath.Join(root, "operations")
	info, e := os.Lstat(dir)
	if os.IsNotExist(e) {
		return d
	}
	if e != nil || !info.IsDir() || privatefs.Perm(dir, info) != 0700 {
		d.Incomplete = true
		return d
	}
	entries, e := os.ReadDir(dir)
	if e != nil {
		d.Incomplete = true
		return d
	}
	seen := map[string]bool{}
	for _, file := range entries {
		if ok, _ := filepath.Match(d.Date+"-*.json", file.Name()); !ok {
			continue
		}
		info, e := file.Info()
		if e != nil || !info.Mode().IsRegular() || privatefs.Perm(filepath.Join(dir, file.Name()), info) != 0600 || info.Size() > 1<<20 {
			d.Incomplete = true
			continue
		}
		raw, e := os.ReadFile(filepath.Join(dir, file.Name()))
		var op syncOperation
		if e != nil || json.Unmarshal(raw, &op) != nil {
			d.Incomplete = true
			continue
		}
		d.Wakes++
		if op.Collected >= op.Started {
			d.Collections++
			d.CollectionMS += op.Collected - op.Started
		}
		matchEnd := op.Finished
		if op.CatchupStarted >= op.Collected && op.CatchupStarted > 0 && op.CatchupStarted <= op.Finished {
			matchEnd = op.CatchupStarted
			if op.CatchupCollected >= op.CatchupStarted && op.CatchupCollected <= op.Finished {
				d.Collections++
				d.CollectionMS += op.CatchupCollected - op.CatchupStarted
			}
		}
		if op.Bridge > 0 {
			d.Matches++
			d.MatchingMS += matchEnd - op.Bridge
		}
		if op.Published > 0 {
			d.Publications++
		}
		for _, c := range op.Calls {
			d.Submitted += c.Submitted
			d.WireBytes += c.Bytes
			if c.End == 0 {
				d.IncompleteCalls++
				continue
			}
			if seen[c.Wire] {
				d.RepeatedWires++
			}
			seen[c.Wire] = true
			d.ProviderCalls++
			d.Resolved += c.Resolved
			d.Assigned += c.Assigned
			d.InputTokens += c.Input
			d.OutputTokens += c.Output
			d.ProviderMS += c.End - c.Start
			if c.Cached == nil {
				d.UnknownCacheCalls++
			} else {
				d.CachedInputTokens += *c.Cached
			}
		}
	}
	return d
}
