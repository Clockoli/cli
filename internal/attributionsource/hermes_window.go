package attributionsource

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/hermesinput"
)

// HermesEvidence binds the native row to the collector's UID-based observation.
// No message text or tool output survives this transaction.
type HermesEvidence struct {
	Row, Millis int64
	UID         string
}
type HermesInputs struct {
	Digest     string
	Sessions   map[string][]HermesEvidence
	Roots      map[string]string
	Continuity map[string]string
}

// ReadHermesInputs checks the exact inputs consumed by the selected projection.
// The WAL can change independently in other sessions or after the cutoff.
func ReadHermesInputs(ctx context.Context, path, from, to string, inventory map[string]Entry) (HermesInputs, error) {
	return readHermesInputs(ctx, path, from, to, inventory, nil)
}

// VerifyPrefix allows a later direct turn in a still-running session.
// Only the exact prepared prefix is published. A deletion, insertion into
// that prefix, edit, or change in native ownership invalidates the batch.
func (h HermesInputs) VerifyPrefix(ctx context.Context, path, from, to string, inventory map[string]Entry) error {
	current, err := readHermesInputs(ctx, path, from, to, inventory, &h)
	if err != nil || current.Digest != h.Digest {
		return errors.New("selected Hermes user evidence changed")
	}
	return nil
}
func readHermesInputs(ctx context.Context, path, from, to string, inventory map[string]Entry, baseline *HermesInputs) (HermesInputs, error) {
	var out HermesInputs
	lo, e := time.Parse(time.RFC3339Nano, from)
	hi, e2 := time.Parse(time.RFC3339Nano, to)
	if e != nil || e2 != nil || !lo.Before(hi) {
		return out, errors.New("invalid Hermes window")
	}
	ids := []string{}
	for _, v := range inventory {
		if v.Agent == "hermes" {
			if v.SourcePath != path || v.NativeSessionID == "" {
				return out, errors.New("Hermes selection mismatch")
			}
			ids = append(ids, v.NativeSessionID)
		}
	}
	if len(ids) == 0 {
		return out, errors.New("empty Hermes selection")
	}
	sort.Strings(ids)
	db, e := readOnly(path, false)
	if e != nil {
		return out, e
	}
	defer db.Close()
	tx, e := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return out, e
	}
	defer tx.Rollback()
	index, e := hermesLiveMessageIndex(ctx, tx)
	if e != nil {
		return out, e
	}
	idx := "\"" + strings.ReplaceAll(index, "\"", "\"\"") + "\""
	stmt, e := tx.PrepareContext(ctx, "SELECT id,timestamp,message_uid,content FROM messages INDEXED BY "+idx+" WHERE session_id=? AND timestamp>=? AND timestamp<? AND role='user' AND display_kind IS NULL AND coalesce(_compressed_summary,0)=0 ORDER BY timestamp,id")
	if e != nil {
		return out, e
	}
	defer stmt.Close()
	out.Sessions = map[string][]HermesEvidence{}
	out.Roots = map[string]string{}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	parents := map[string]string{}
	for _, id := range ids {
		var parent, kind, cwd, repo, branch sql.NullString
		var started float64
		e = tx.QueryRowContext(ctx, "SELECT parent_session_id,created_source,started_at,cwd,git_repo_root,git_branch FROM sessions WHERE id=?", id).Scan(&parent, &kind, &started, &cwd, &repo, &branch)
		if e != nil || kind.Valid && kind.String != "tui" && kind.String != "unknown" || started >= float64(hi.UnixMilli())/1000 {
			return out, errors.New("unverified Hermes session")
		}
		var proof map[int64]bool
		if kind.String == "unknown" {
			proof, e = hermesinput.Deliveries(ctx, tx, id, float64(lo.UnixMilli())/1000, float64(hi.UnixMilli())/1000)
			if e != nil {
				return out, e
			}
		}
		parents[id] = parent.String
		if e = enc.Encode([]any{id, parent, kind, started, cwd, repo, branch}); e != nil {
			return out, e
		}
		rows, e := stmt.QueryContext(ctx, id, float64(lo.UnixMilli())/1000, float64(hi.UnixMilli())/1000)
		if e != nil {
			return out, e
		}
		for (baseline == nil || len(out.Sessions[id]) < len(baseline.Sessions[id])) && rows.Next() {
			var mid int64
			var ts float64
			var uid, body sql.NullString
			if e = rows.Scan(&mid, &ts, &uid, &body); e != nil {
				break
			}
			if kind.String == "unknown" && !proof[mid] {
				continue
			}
			if e = enc.Encode([]any{mid, ts, uid, body}); e != nil {
				break
			}
			whole, fraction := math.Modf(ts)
			ms := time.Unix(int64(whole), int64(fraction*1e9)).UnixMilli()
			out.Sessions[id] = append(out.Sessions[id], HermesEvidence{mid, ms, uid.String})
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return out, e
		}
		if len(out.Sessions[id]) == 0 {
			return out, errors.New("Hermes direct evidence changed")
		}
	}
	// Only unbranched, native compression can carry task context.
	// A missing direct turn in an unselected session breaks the chain.
	out.Continuity = map[string]string{}
	var hasReason bool
	if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('sessions') WHERE name='end_reason')").Scan(&hasReason); e != nil {
		return out, e
	}
	for _, id := range ids {
		group := id
		seenGroup := map[string]bool{}
		for hasReason && parents[group] != "" {
			if seenGroup[group] {
				return out, errors.New("cyclic compression")
			}
			seenGroup[group] = true
			var ok bool
			parent := parents[group]
			if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sessions WHERE id=?1 AND created_source='tui' AND end_reason='compression' AND (SELECT count(*) FROM sessions WHERE parent_session_id=?1 AND created_source='tui')=1 AND (?2 OR NOT EXISTS(SELECT 1 FROM messages INDEXED BY "+idx+" WHERE session_id=?1 AND role='user' AND display_kind IS NULL AND coalesce(_compressed_summary,0)=0)))", parent, len(out.Sessions[parent]) > 0).Scan(&ok); e != nil {
				return out, e
			}
			if !ok {
				break
			}
			if prev := out.Continuity[parent]; prev != "" {
				group = prev
				break
			}
			if _, known := parents[parent]; !known {
				var grand sql.NullString
				if e = tx.QueryRowContext(ctx, "SELECT parent_session_id FROM sessions WHERE id=?", parent).Scan(&grand); e != nil {
					return out, e
				}
				parents[parent] = grand.String
			}
			group = parent
			if group == id {
				return out, errors.New("cyclic compression")
			}
		}
		out.Continuity[id] = group
		if e = enc.Encode([]string{id, group}); e != nil {
			return out, e
		}
	}
	// Only ancestor IDs are needed for compression lineage. Do not import
	// pre-window instructions, session summaries or tool bodies.
	for _, id := range ids {
		root := id
		seen := map[string]bool{}
		for parents[root] != "" {
			if seen[root] {
				return out, errors.New("cyclic Hermes ancestry")
			}
			seen[root] = true
			next := parents[root]
			if _, ok := parents[next]; !ok {
				var parent sql.NullString
				e = tx.QueryRowContext(ctx, "SELECT parent_session_id FROM sessions WHERE id=?", next).Scan(&parent)
				if errors.Is(e, sql.ErrNoRows) {
					break
				}
				if e != nil {
					return out, e
				}
				parents[next] = parent.String
			}
			root = next
		}
		out.Roots[id] = root
		if e = enc.Encode([]string{id, root}); e != nil {
			return out, e
		}
	}
	if e = tx.Commit(); e != nil {
		return out, e
	}
	out.Digest = hex.EncodeToString(hash.Sum(nil))
	return out, nil
}
