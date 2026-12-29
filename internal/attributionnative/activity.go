// Package attributionnative reproduces the reference-blind activity snapshot builder.
// It accepts explicit, existing local inputs; it never discovers or selects sources.
package attributionnative

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/attributionopencode"
	_ "modernc.org/sqlite"

	"github.com/Clockoli/cli/internal/hermesinput"
)

func effectiveCutoff(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || !(strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "+00:00")) || !t.Equal(t.Truncate(time.Millisecond)) {
		return time.Time{}, fmt.Errorf("invalid UTC millisecond cutoff %q", s)
	}
	return t.UTC(), nil
}

func keyed(key []byte, domain string, values ...string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.Join(append([]string{domain}, values...), "\x00")))
	return hex.EncodeToString(mac.Sum(nil))[:24]
}
func corpusAlias(key []byte, event string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("E\x00" + event))
	return "E" + hex.EncodeToString(mac.Sum(nil))[:20]
}
func isoBefore(value any, cutoff time.Time) string {
	var t time.Time
	var err error
	switch v := value.(type) {
	case string:
		// Python datetime.fromisoformat accepts both a space and T, and Z.
		s := strings.ReplaceAll(v, "Z", "+00:00")
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02T15:04:05.999999999-07:00"} {
			t, err = time.Parse(layout, s)
			if err == nil {
				break
			}
		}
		if err != nil {
			return ""
		}
	case float64:
		t = time.Unix(0, int64(v*1e9)).UTC()
	case int64:
		t = time.Unix(v, 0).UTC()
	default:
		return ""
	}
	if !t.Before(cutoff) {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}
func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if idx := ai.IndexedCodex(f, false); idx != nil {
		return idx.Digest()
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type boundary struct{ Logical, Start, End, Status, Turn string }
type nativeTurn struct{ Start, End, Status string }

func stringValue(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func codexBoundariesBefore(path, sourceID string, idKey, aliasKey []byte, cutoff time.Time) (map[string]boundary, string, map[string]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", nil, err
	}
	defer f.Close()
	records := map[string]struct{ turn, stamp string }{}
	turns := map[string]*nativeTurn{}
	counts := map[string]int{}
	active, nativeID := "", ""
	delegated := false
	reader := bufio.NewReader(f)
	idx := ai.IndexedCodex(f, false)
	lineNumber := 0
	for {
		var raw []byte
		var e error
		if idx != nil {
			lineNumber, _, raw, e = idx.Next()
		} else {
			lineNumber++
			raw, e = reader.ReadBytes('\n')
		}
		if e != nil && e != io.EOF {
			return nil, "", nil, e
		}
		if len(raw) == 0 && e == io.EOF {
			break
		}
		var d map[string]any
		if json.Unmarshal(raw, &d) != nil {
			counts["malformed_line"]++
			if e == io.EOF {
				break
			}
			continue
		}
		p, _ := d["payload"].(map[string]any)
		kind := stringValue(d["type"])
		stamp := isoBefore(d["timestamp"], cutoff)
		if kind == "session_meta" && p != nil {
			if id := stringValue(p["id"]); id != "" {
				nativeID = id
			}
			_, hasSource := p["source"].(map[string]any)
			delegated = stringValue(p["parent_thread_id"]) != "" || (hasSource && len(p["source"].(map[string]any)) > 0)
			if delegated {
				break
			}
		}
		if stamp == "" || p == nil {
			if e == io.EOF {
				break
			}
			continue
		}
		typ := stringValue(p["type"])
		tid := stringValue(p["turn_id"])
		switch {
		case kind == "event_msg" && typ == "task_started" && tid != "":
			active = tid
			rec := turns[tid]
			if rec == nil {
				rec = &nativeTurn{Status: "incomplete"}
				turns[tid] = rec
			}
			if rec.Start != "" {
				rec.Status = "conflict"
				counts["duplicate_start"]++
			} else {
				rec.Start = stamp
			}
		case kind == "event_msg" && (typ == "task_complete" || typ == "turn_aborted") && tid != "":
			rec := turns[tid]
			if rec == nil {
				rec = &nativeTurn{Status: "incomplete"}
				turns[tid] = rec
			}
			if rec.End != "" {
				rec.Status = "conflict"
				counts["duplicate_end"]++
			} else {
				rec.End = stamp
				if rec.Start != "" {
					if typ == "task_complete" {
						rec.Status = "completed"
					} else {
						rec.Status = "aborted"
					}
				} else {
					rec.Status = "missing_start"
				}
			}
			if active == tid {
				active = ""
			}
		case kind == "response_item" && typ == "message" && p["role"] == "user":
			eid := "C" + keyed(idKey, "event", "codex", sourceID, fmt.Sprintf("line:%d", lineNumber))
			records[corpusAlias(aliasKey, eid)] = struct{ turn, stamp string }{active, stamp}
			counts["user_messages"]++
		}
		if e == io.EOF {
			break
		}
	}
	if delegated {
		return map[string]boundary{}, "", map[string]int{"delegated_file": 1}, nil
	}
	logical := ""
	if nativeID != "" {
		logical = "S" + keyed(aliasKey, "native_codex_session", nativeID)
	}
	out := map[string]boundary{}
	for alias, r := range records {
		rec := turns[r.turn]
		if rec == nil || rec.Start == "" || rec.Start > r.stamp || (rec.End != "" && r.stamp > rec.End) {
			out[alias] = boundary{Logical: logical, Status: "no_reliable_native_turn"}
			counts["unbounded_user_message"]++
			continue
		}
		status := rec.Status
		if rec.End != "" && rec.End < rec.Start {
			status = "conflict"
		}
		end := ""
		if status == "completed" || status == "aborted" {
			end = rec.End
		}
		keyID := nativeID
		if keyID == "" {
			keyID = sourceID
		}
		out[alias] = boundary{logical, rec.Start, end, status, "T" + keyed(aliasKey, "native_codex_turn", keyID, r.turn)}
		counts["native_turn_associated"]++
	}
	return out, logical, counts, nil
}

// Config names the unchanged source artifacts and the create-once output. No
// source discovery or live collector is performed by this package.
type Config struct {
	Generic                                                                                               map[string]attributionsource.GenericSegment
	Corpus, SourceIndex, Inventory, HermesState, IdentityKey, AliasKey, Output, CutoffUTC, CohortStartUTC string
	HermesLive                                                                                            bool
}
type Result struct {
	Counts        map[string]int
	ActivityCount int
	// HermesInputFingerprint covers selected session identity, origin and start
	// in this stage's WAL snapshot; it does not cover message edits/deletes.
	HermesInputFingerprint string
}
type inventoryEntry struct {
	Agent           string `json:"agent"`
	SourcePath      string `json:"source_path"`
	NativeSessionID string `json:"native_session_id"`
}
type source struct{ agent, title, fingerprint string }

func readOnly(path string, immutable bool) (*sql.DB, error) {
	q := "?mode=ro"
	if immutable {
		q += "&immutable=1"
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+q)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec("pragma query_only=on"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

const schema = `create table activities(activity_alias text primary key,event_alias text unique,agent text,logical_alias text,utc text,native_start text,native_end text,native_status text,native_turn_alias text,source_id text,title text,repository text,branch text,chunks_json text,typed_refs_json text,partial integer,prior_events_json text);create index activity_time on activities(utc);create index activity_lineage on activities(logical_alias,utc);create index activity_turn on activities(native_turn_alias);create virtual table activity_fts using fts5(activity_alias unindexed,text,tokenize='unicode61 remove_diacritics 2');`

// Build builds the same activity and FTS projections as prepare_activity.py.
// Output must not exist. On error a partial output is removed.
func Build(ctx context.Context, c Config) (Result, error) {
	return build(ctx, c, false)
}

// BuildSealed reads a caller-verified immutable Hermes snapshot, without
// creating WAL/SHM sidecars. The activity algorithm remains identical.
func BuildSealed(ctx context.Context, c Config) (Result, error) {
	return build(ctx, c, true)
}

func build(ctx context.Context, c Config, immutableState bool) (Result, error) {
	result := Result{Counts: map[string]int{}}
	counts := result.Counts
	cutoff, err := effectiveCutoff(c.CutoffUTC)
	if err != nil {
		return result, err
	}
	if c.HermesLive && c.CohortStartUTC == "" {
		return result, errors.New("live Hermes cohort start required")
	}
	cohortStart := ""
	if c.CohortStartUTC != "" {
		start, e := effectiveCutoff(c.CohortStartUTC)
		if e != nil || !start.Before(cutoff) {
			return result, errors.New("invalid cohort start")
		}
		cohortStart = start.Format("2006-01-02T15:04:05.000Z")
	}
	idKey, err := os.ReadFile(c.IdentityKey)
	if err != nil {
		return result, err
	}
	aliasKey, err := os.ReadFile(c.AliasKey)
	if err != nil {
		return result, err
	}
	inventoryBytes, err := os.ReadFile(c.Inventory)
	if err != nil {
		return result, err
	}
	var inventory map[string]inventoryEntry
	if err = json.Unmarshal(inventoryBytes, &inventory); err != nil {
		return result, err
	}
	corpus, err := readOnly(c.Corpus, true)
	if err != nil {
		return result, err
	}
	defer corpus.Close()
	index, err := readOnly(c.SourceIndex, true)
	if err != nil {
		return result, err
	}
	defer index.Close()

	sources := map[string]source{}
	rows, err := index.QueryContext(ctx, "select source_id,agent,title,source_fingerprint from sources")
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var sid, agent, fingerprint string
		var title sql.NullString
		if err = rows.Scan(&sid, &agent, &title, &fingerprint); err != nil {
			break
		}
		sources[sid] = source{agent, title.String, fingerprint}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return result, err
	}
	native := map[string]boundary{}
	codexLogical := map[string]string{}
	for sid, s := range sources {
		if s.agent == "opencode" {
			entry, ok := inventory[sid]
			if !ok || entry.Agent != "opencode" || entry.NativeSessionID == "" || entry.SourcePath == "" {
				return result, fmt.Errorf("OpenCode inventory incomplete")
			}
			snapshot, e := attributionopencode.ReadWindow(ctx, entry.SourcePath, c.CohortStartUTC, c.CutoffUTC)
			if e != nil || attributionopencode.Verify(s.fingerprint, snapshot) != nil || !snapshot.Sessions[entry.NativeSessionID] {
				return result, fmt.Errorf("OpenCode native source changed")
			}
			for _, user := range snapshot.Users {
				if user.SessionID != entry.NativeSessionID || user.Timestamp >= cutoff.Format("2006-01-02T15:04:05.000Z") || cohortStart != "" && user.Timestamp < cohortStart {
					continue
				}
				eid := "O" + keyed(idKey, "event", "opencode", sid, fmt.Sprintf("message:%s:%d", user.MessageID, user.Ordinal))
				native[corpusAlias(aliasKey, eid)] = boundary{Status: "user_message_boundary_only"}
			}
			continue
		}
		if s.agent == "claude" {
			entry, ok := inventory[sid]
			if !ok || entry.Agent != "claude" || entry.NativeSessionID == "" || entry.SourcePath == "" {
				return result, fmt.Errorf("Claude source inventory incomplete")
			}
			st, e := os.Stat(entry.SourcePath)
			if e != nil || !st.Mode().IsRegular() {
				return result, fmt.Errorf("Claude source unavailable")
			}
			hash, e := fileHash(entry.SourcePath)
			if e != nil || hash != s.fingerprint {
				return result, fmt.Errorf("Claude source changed")
			}
			continue
		}
		if s.agent != "codex" {
			continue
		}
		entry, ok := inventory[sid]
		if !ok || entry.Agent != "codex" || entry.SourcePath == "" {
			counts["codex_source_unavailable"]++
			continue
		}
		st, e := os.Stat(entry.SourcePath)
		if e != nil || !st.Mode().IsRegular() {
			counts["codex_snapshot_hash_mismatch"]++
			continue
		}
		hash, e := fileHash(entry.SourcePath)
		if e != nil {
			return result, e
		}
		if hash != s.fingerprint {
			counts["codex_snapshot_hash_mismatch"]++
			continue
		}
		mapped, logical, sub, e := codexBoundariesBefore(entry.SourcePath, sid, idKey, aliasKey, cutoff)
		if e != nil {
			return result, e
		}
		if after, e := fileHash(entry.SourcePath); e != nil || after != s.fingerprint {
			return result, fmt.Errorf("Codex source changed while reading")
		}
		for k, v := range mapped {
			native[k] = v
		}
		codexLogical[sid] = logical
		for k, v := range sub {
			counts[k] += v
		}
	}
	hermesNative := map[string]string{}
	hasHermes := false
	for sid, entry := range inventory {
		if entry.Agent == "hermes" {
			hasHermes = true
		}
		if entry.Agent == "hermes" && entry.NativeSessionID != "" {
			hermesNative[entry.NativeSessionID] = sid
		}
	}
	if hasHermes && c.HermesState == "" {
		return result, errors.New("selected Hermes state mismatch")
	}
	origin := map[string]string{}
	verified := map[string]bool{}
	verify := func(db hermesinput.Reader, id, sid string) error {
		var lower float64
		if cohortStart != "" {
			stamp, _ := effectiveCutoff(c.CohortStartUTC)
			lower = float64(stamp.UnixMilli()) / 1000
		}
		proof, e := hermesinput.Deliveries(ctx, db, id, lower, float64(cutoff.UnixMilli())/1000)
		if e != nil {
			return e
		}
		for row := range proof {
			eid := "H" + keyed(idKey, "event", "hermes", sid, fmt.Sprintf("row:%d", row))
			verified[corpusAlias(aliasKey, eid)] = true
		}
		return nil
	}
	if len(hermesNative) != 0 {
		state, err := readOnly(c.HermesState, immutableState && !c.HermesLive)
		if err != nil {
			return result, err
		}
		defer state.Close()
		if c.HermesLive {
			tx, e := state.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if e != nil {
				return result, e
			}
			defer tx.Rollback()
			ids := make([]string, 0, len(hermesNative))
			for id := range hermesNative {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			h := sha256.New()
			for _, id := range ids {
				var kind sql.NullString
				var started float64
				e = tx.QueryRowContext(ctx, "select created_source,started_at from sessions where id=? and started_at<?", id, float64(cutoff.UnixMilli())/1000).Scan(&kind, &started)
				if errors.Is(e, sql.ErrNoRows) {
					return result, errors.New("selected Hermes session missing")
				}
				if e != nil {
					return result, e
				}
				if kind.String == "unknown" {
					if e = verify(tx, id, hermesNative[id]); e != nil {
						return result, e
					}
				}
				if kind.Valid {
					origin[hermesNative[id]] = kind.String
				} else {
					origin[hermesNative[id]] = "legacy_null"
				}
				encoded, e := json.Marshal([]any{id, kind.String, kind.Valid, started})
				if e != nil {
					return result, e
				}
				io.WriteString(h, string(encoded)+"\n")
			}
			result.HermesInputFingerprint = hex.EncodeToString(h.Sum(nil))
		} else {
			stateRows, err := state.QueryContext(ctx, "select id,coalesce(created_source,\"legacy_null\") from sessions where started_at<?", float64(cutoff.UnixMilli())/1000)
			if err != nil {
				return result, err
			}
			for stateRows.Next() {
				var id, kind string
				if err = stateRows.Scan(&id, &kind); err != nil {
					break
				}
				if sid, ok := hermesNative[id]; ok {
					origin[sid] = kind
				}
			}
			if err == nil {
				err = stateRows.Err()
			}
			stateRows.Close()
			if err == nil {
				for id, sid := range hermesNative {
					if origin[sid] == "unknown" {
						if err = verify(state, id, sid); err != nil {
							return result, err
						}
					}
				}
			}
			if err != nil {
				return result, err
			}
		}
		counts["hermes_session_origin_rows"] = len(origin)
	}
	f, err := os.OpenFile(c.Output, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return result, err
	}
	f.Close()
	success := false
	defer func() {
		if !success {
			os.Remove(c.Output)
		}
	}()
	db, err := sql.Open("sqlite", c.Output)
	if err != nil {
		return result, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, schema); err != nil {
		return result, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	query := "select event_alias,source_id,logical_alias,utc,agent,repository,branch,chunks_json,typed_refs_json,partial from segments where utc<?"
	args := []any{cutoff.UTC().Format("2006-01-02T15:04:05.000Z")}
	if cohortStart != "" {
		query += " and utc>=?"
		args = append(args, cohortStart)
	}
	query += " order by utc,event_alias"
	segments, err := corpus.QueryContext(ctx, query, args...)
	if err != nil {
		return result, err
	}
	insert, err := tx.PrepareContext(ctx, "insert into activities values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")
	if err != nil {
		segments.Close()
		return result, err
	}
	defer insert.Close()
	fts, err := tx.PrepareContext(ctx, "insert into activity_fts values(?,?)")
	if err != nil {
		segments.Close()
		return result, err
	}
	defer fts.Close()
	for segments.Next() {
		var event, sid, logical, utc, agent, chunksJSON, refsJSON string
		var repo, branch sql.NullString
		var partial int
		if err = segments.Scan(&event, &sid, &logical, &utc, &agent, &repo, &branch, &chunksJSON, &refsJSON, &partial); err != nil {
			break
		}
		if agent == "hermes" {
			if origin[sid] == "subagent" {
				counts["hermes_subagent_excluded"]++
				continue
			}
			if origin[sid] != "tui" && origin[sid] != "legacy_null" && !(origin[sid] == "unknown" && verified[event]) {
				counts["hermes_nonhuman_or_unverified_excluded"]++
				continue
			}
		}
		if agent == "codex" {
			if _, ok := codexLogical[sid]; !ok {
				counts["codex_not_verified_excluded"]++
				continue
			}
		}
		b, hasBoundary := native[event]
		if agent != "codex" && agent != "claude" && agent != "hermes" && agent != "opencode" {
			r, ok := c.Generic[event]
			if !ok || r.Agent != agent || !r.Allowed() || r.Source != sid || r.Stamp() != utc {
				return result, fmt.Errorf("unverified generic source")
			}
			b = boundary{Start: utc, Status: "user_message_boundary_only"}
			if r.Turn != "" {
				b.Turn = keyed(aliasKey, "generic-turn", r.Turn)
			}
			if r.End.After(r.Start) {
				b.End = r.End.UTC().Format("2006-01-02T15:04:05.000Z")
				b.Status = "completed"
			}
			hasBoundary = true
		}
		if agent == "opencode" && !hasBoundary {
			return result, fmt.Errorf("OpenCode native user identity mismatch")
		}
		if agent == "codex" && !hasBoundary {
			counts["codex_user_without_boundary_record"]++
		}
		if agent == "codex" {
			if b.Logical != "" {
				logical = b.Logical
			} else if codexLogical[sid] != "" {
				logical = codexLogical[sid]
			}
		}
		activity := "A" + keyed(aliasKey, "activity", event)
		var chunks []string
		if err = json.Unmarshal([]byte(chunksJSON), &chunks); err != nil {
			break
		}
		title := sources[sid].title
		if len([]rune(title)) > 180 {
			title = string([]rune(title)[:180])
		}
		status := "no_reliable_native_turn"
		if agent == "hermes" || agent == "opencode" {
			status = "user_message_boundary_only"
		} else if hasBoundary {
			status = b.Status
		}
		nullable := func(s string) any {
			if s == "" {
				return nil
			}
			return s
		}
		if _, err = insert.ExecContext(ctx, activity, event, agent, logical, utc, nullable(b.Start), nullable(b.End), status, nullable(b.Turn), sid, nullable(title), repo, branch, chunksJSON, refsJSON, partial, "[]"); err != nil {
			break
		}
		text := strings.Join([]string{title, strings.Join(chunks, " "), repo.String, branch.String}, " ")
		if _, err = fts.ExecContext(ctx, activity, text); err != nil {
			break
		}
		counts["activities_"+agent]++
		if partial != 0 {
			counts["partial_context"]++
		}
		counts["native_status_"+status]++
	}
	if err == nil {
		err = segments.Err()
	}
	segments.Close()
	if err != nil {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	// Python first commits all rows, then computes the last four lineage events,
	// filters them to 72 hours, and retains only the last two eligible aliases.
	priorRows, err := db.QueryContext(ctx, "select activity_alias,logical_alias,utc from activities order by logical_alias,utc,activity_alias")
	if err != nil {
		return result, err
	}
	type previous struct {
		when  time.Time
		alias string
	}
	recent := map[string][]previous{}
	updates := map[string]string{}
	for priorRows.Next() {
		var alias, lineage, stamp string
		if err = priorRows.Scan(&alias, &lineage, &stamp); err != nil {
			break
		}
		now, e := time.Parse("2006-01-02T15:04:05.000Z", stamp)
		if e != nil {
			err = e
			break
		}
		prev := recent[lineage]
		start := len(prev) - 4
		if start < 0 {
			start = 0
		}
		prior := []string{}
		for _, p := range prev[start:] {
			delta := now.Sub(p.when)
			if delta >= 0 && delta <= 72*time.Hour {
				prior = append(prior, p.alias)
			}
		}
		if len(prior) > 2 {
			prior = prior[len(prior)-2:]
		}
		updates[alias] = "[]"
		if len(prior) > 0 {
			updates[alias] = `["` + strings.Join(prior, `", "`) + `"]`
		}
		recent[lineage] = append(prev, previous{now, alias})
	}
	if err == nil {
		err = priorRows.Err()
	}
	priorRows.Close()
	if err != nil {
		return result, err
	}
	aliases := make([]string, 0, len(updates))
	for alias := range updates {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, "update activities set prior_events_json=? where activity_alias=?")
	if err != nil {
		return result, err
	}
	defer stmt.Close()
	for _, alias := range aliases {
		if _, err = stmt.ExecContext(ctx, updates[alias], alias); err != nil {
			return result, err
		}
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	if _, err = db.ExecContext(ctx, "pragma optimize"); err != nil {
		return result, err
	}
	if err = os.Chmod(c.Output, 0600); err != nil {
		return result, err
	}
	result.ActivityCount = counts["activities_codex"] + counts["activities_claude"] + counts["activities_hermes"]
	success = true
	return result, nil
}

// ActivityAlias follows the normal native activity identity mapping.
func ActivityAlias(key []byte, event string) string { return "A" + keyed(key, "activity", event) }
