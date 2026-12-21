package attributioncorpus

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Clockoli/cli/pkg/ai"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionsource"
	_ "modernc.org/sqlite"
)

// Config requires the existing, frozen Python source index and authorized
// source inventory. Build does not ingest arbitrary native sources or labels.
type Config struct {
	Generic map[string]attributionsource.GenericSegment
	// Optional, private in-memory projection keyed by the native event alias.
	Actions                                                                                       map[string]string
	SourceIndex, Inventory, HermesState, IdentityKey, AliasKey, Output, CutoffUTC, CohortStartUTC string
	HermesLive                                                                                    bool
}

// HermesInputFingerprint hashes selected session identity, origin and start time
// from this stage's read transaction. It does not fingerprint messages or prove
// consistency with a separate source-index stage.
type Result struct {
	Counts                 map[string]int
	HermesInputFingerprint string
}
type sourceRow struct{ ID, Agent, Lineage, Repository, Branch, Fingerprint string }
type indexRow struct {
	Source, UTC, Request string
	Inherited            bool
}
type inventoryRow struct {
	Agent           string `json:"agent"`
	SourcePath      string `json:"source_path"`
	NativeSessionID string `json:"native_session_id"`
}

func effectiveCutoff(s string) (time.Time, string, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || !(strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "+00:00")) || !t.Equal(t.Truncate(time.Millisecond)) {
		return time.Time{}, "", errors.New("cutoff must be UTC with millisecond precision")
	}
	return t, t.UTC().Format("2006-01-02T15:04:05.000Z"), nil
}

const schema = `create table segments(event_alias text primary key,source_id text,logical_alias text,utc text,agent text,repository text,branch text,native_length integer,index_length integer,redacted_length integer,chunks_json text,typed_refs_json text,redactions_json text,partial integer,prior_events_json text);create virtual table fts using fts5(event_alias unindexed,text,tokenize='unicode61 remove_diacritics 2');create index by_lineage on segments(logical_alias,utc);`

func openReadOnly(path string, immutable bool) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("missing read-only input")
	}
	q := "?mode=ro"
	if immutable {
		q += "&immutable=1"
	}
	db, e := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+q)
	if e != nil {
		return nil, e
	}
	if _, e = db.Exec("pragma query_only=on"); e != nil {
		db.Close()
		return nil, e
	}
	return db, nil
}
func fileDigest(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	if idx := ai.IndexedCodex(f, false); idx != nil {
		return idx.Digest()
	}
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }
func readIndex(db *sql.DB, start, cutoff string) (map[string]sourceRow, map[string]indexRow, error) {
	sources := map[string]sourceRow{}
	rows, e := db.Query("select source_id,agent,lineage_id,repository,branch,source_fingerprint from sources where agent in ('codex','claude','hermes','opencode','kimi','kilocode','crush')")
	if e != nil {
		return nil, nil, e
	}
	for rows.Next() {
		var id, agent, fp string
		var lineage, repo, branch sql.NullString
		if e = rows.Scan(&id, &agent, &lineage, &repo, &branch, &fp); e != nil {
			break
		}
		sources[id] = sourceRow{id, agent, lineage.String, repo.String, branch.String, fp}
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return nil, nil, e
	}
	indexed := map[string]indexRow{}
	query := "select segment_id,source_id,utc,inherited_copy,request from segments where utc<?"
	args := []any{cutoff}
	if start != "" {
		query += " and utc>=?"
		args = append(args, start)
	}
	rows, e = db.Query(query, args...)
	if e != nil {
		return nil, nil, e
	}
	for rows.Next() {
		var id, sid, stamp string
		var inherited int
		var request sql.NullString
		if e = rows.Scan(&id, &sid, &stamp, &inherited, &request); e != nil {
			break
		}
		if _, ok := sources[sid]; ok {
			indexed[id] = indexRow{sid, stamp, request.String, inherited != 0}
		}
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	return sources, indexed, e
}

type codexRecord struct {
	Type    string `json:"type"`
	Payload struct {
		Type           string `json:"type"`
		Role           string `json:"role"`
		ParentThreadID any    `json:"parent_thread_id"`
		Source         any    `json:"source"`
		Content        []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"payload"`
}

func isDelegate(source any) bool {
	if source == nil {
		return false
	}
	m, ok := source.(map[string]any)
	return ok && len(m) > 0
}
func scanLines(path string, fn func(int, []byte) (bool, error)) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	r := bufio.NewReader(f)
	idx := ai.IndexedCodex(f, false)
	for n := 1; ; n++ {
		var line []byte
		var readErr error
		if idx != nil {
			n, _, line, readErr = idx.Next()
		} else {
			line, readErr = r.ReadBytes('\n')
		}
		if len(line) > 0 {
			// Python open(errors='replace') replaces invalid UTF-8 before JSON parsing.
			stop, e := fn(n, []byte(strings.ToValidUTF8(string(line), "\ufffd")))
			if e != nil {
				return e
			}
			if stop {
				return nil
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
	}
}
func pyTime(s string) (time.Time, error) {
	s = strings.ReplaceAll(s, "Z", "+00:00")
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00"} {
		if t, e := time.Parse(layout, s); e == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("invalid source timestamp")
}

// Build creates the Python-compatible corpus schema and FTS rows in a new
// owner-private SQLite file. It never overwrites a frozen artifact.
func Build(ctx context.Context, c Config) (result Result, err error) {
	return build(ctx, c, false)
}

// BuildSealed uses an immutable, sidecar-free Hermes snapshot. Native source
// parsing and every Python-derived sanitizer rule remain identical to Build.
func BuildSealed(ctx context.Context, c Config) (Result, error) {
	return build(ctx, c, true)
}

func build(ctx context.Context, c Config, immutableState bool) (result Result, err error) {
	result.Counts = map[string]int{}
	counts := result.Counts
	until, cutoff, err := effectiveCutoff(c.CutoffUTC)
	if err != nil {
		return result, err
	}
	var cohort time.Time
	if c.HermesLive && c.CohortStartUTC == "" {
		return result, errors.New("live Hermes cohort start required")
	}
	if c.CohortStartUTC != "" {
		cohort, _, err = effectiveCutoff(c.CohortStartUTC)
		if err != nil || !cohort.Before(until) {
			return result, errors.New("invalid cohort start")
		}
	}
	if c.Output == "" || c.SourceIndex == "" || c.Inventory == "" || c.IdentityKey == "" || c.AliasKey == "" {
		return result, errors.New("corpus input/output paths required")
	}
	for _, input := range []string{c.SourceIndex, c.Inventory, c.HermesState, c.IdentityKey, c.AliasKey} {
		if input == c.Output {
			return result, errors.New("output aliases input")
		}
	}
	idKey, e := os.ReadFile(c.IdentityKey)
	if e != nil {
		return result, e
	}
	aliasKey, e := os.ReadFile(c.AliasKey)
	if e != nil {
		return result, e
	}
	raw, e := os.ReadFile(c.Inventory)
	if e != nil {
		return result, e
	}
	var inventory map[string]inventoryRow
	if e = json.Unmarshal(raw, &inventory); e != nil {
		return result, e
	}
	idx, e := openReadOnly(c.SourceIndex, true)
	if e != nil {
		return result, e
	}
	defer idx.Close()
	start := ""
	if !cohort.IsZero() {
		start = cohort.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	sources, indexed, e := readIndex(idx, start, cutoff)
	if e != nil {
		return result, e
	}
	for _, row := range indexed {
		if sources[row.Source].Agent == "claude" {
			counts["indexed_claude_events"]++
		} else {
			counts["indexed_codex_hermes_events"]++
		}
	}
	// Exclusive creation prevents accidental replacement of the frozen corpus.
	f, e := os.OpenFile(c.Output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return result, e
	}
	f.Close()
	complete := false
	defer func() {
		if !complete {
			os.Remove(c.Output)
		}
	}()
	db, e := sql.Open("sqlite", c.Output)
	if e != nil {
		return result, e
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// Build the new, private corpus atomically. Autocommitting each segment,
	// FTS chunk and context update forces a durable journal flush per row.
	// The live source snapshot below uses its own read-only connection.
	out, e := db.BeginTx(ctx, nil)
	if e != nil {
		return result, e
	}
	defer out.Rollback()
	if _, e = out.ExecContext(ctx, schema); e != nil {
		return result, e
	}
	insert, e := out.PrepareContext(ctx, "insert into segments values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")
	if e != nil {
		return result, e
	}
	defer insert.Close()
	fts, e := out.PrepareContext(ctx, "insert into fts values(?,?)")
	if e != nil {
		return result, e
	}
	defer fts.Close()
	seen := map[string]bool{}
	add := func(eid, text string) error {
		row, ok := indexed[eid]
		if !ok || seen[eid] {
			return nil
		}
		s := sources[row.Source]
		text = attributionsource.Instruction(text)
		if matches(synthetic, text) {
			counts["synthetic_user_role_skipped"]++
			return nil
		}
		if row.Inherited {
			counts["inherited_skipped"]++
			return nil
		}
		clean, redactions, short, partial, err := canonicalParts(text)
		if err != nil {
			return err
		}
		alias := DigestAlias(aliasKey, "E", eid)
		if c.Actions != nil && s.Agent == "codex" && len(c.Actions) < 128 {
			if u := actionLink(text); u != "" {
				c.Actions[alias] = u
			}
		}
		logical := s.Lineage
		if logical == "" {
			logical = s.ID
		}
		lineage := DigestAlias(aliasKey, "S", s.Agent+"\x00"+logical)
		if _, e := insert.ExecContext(ctx, alias, row.Source, lineage, row.UTC, s.Agent, SafeMeta(s.Repository, 90), SafeMeta(s.Branch, 90), utf8.RuneCountInString(text), utf8.RuneCountInString(row.Request), utf8.RuneCountInString(clean), jsonString(short), jsonString(typedRefs(clean)), jsonString(redactions), boolInt(partial), "[]"); e != nil {
			return e
		}
		for _, part := range short {
			if _, e := fts.ExecContext(ctx, alias, part); e != nil {
				return e
			}
		}
		seen[eid] = true
		counts["included"]++
		if partial {
			counts["partial"]++
		}
		return nil
	}
	// Source order follows Python's index iteration; no alternative source selector.
	// SELECT * without ORDER BY produces table scan/rowid order for the frozen index.
	rows, e := idx.QueryContext(ctx, "select source_id from sources where agent in ('codex','claude','hermes','opencode','kimi','kilocode','crush')")
	if e != nil {
		return result, e
	}
	sourceOrder := []string{}
	for rows.Next() {
		var sid string
		if e = rows.Scan(&sid); e != nil {
			break
		}
		sourceOrder = append(sourceOrder, sid)
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return result, e
	}
	for id, r := range c.Generic {
		if row, ok := indexed[id]; ok {
			if r.Source != row.Source || r.Agent != sources[row.Source].Agent || IdentityEvent(idKey, r.Agent, r.Source, r.ID) != id || !r.Allowed() {
				return result, errors.New("generic source changed")
			}
			if e = add(id, r.Text); e != nil {
				return result, e
			}
		}
	}
	for _, sid := range sourceOrder {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		s := sources[sid]
		if s.Agent == "opencode" {
			entry, ok := inventory[sid]
			if !ok || entry.Agent != "opencode" || entry.NativeSessionID == "" || entry.SourcePath == "" {
				return result, errors.New("OpenCode source inventory incomplete")
			}
			snapshot, readErr := attributionopencode.ReadWindow(ctx, entry.SourcePath, c.CohortStartUTC, c.CutoffUTC)
			if readErr != nil || attributionopencode.Verify(s.Fingerprint, snapshot) != nil || !snapshot.Sessions[entry.NativeSessionID] {
				return result, errors.New("OpenCode source changed or incomplete")
			}
			for _, user := range snapshot.Users {
				if user.SessionID != entry.NativeSessionID {
					continue
				}
				eid := IdentityEvent(idKey, "opencode", sid, "message:"+user.MessageID+":"+strconv.FormatInt(user.Ordinal, 10))
				row, indexedUser := indexed[eid]
				if !indexedUser {
					continue
				}
				excerpt, excerptErr := attributionsource.RequestExcerpt(user.Text)
				if excerptErr != nil || row.Source != sid || excerpt != row.Request || row.UTC != user.Timestamp {
					return result, errors.New("OpenCode indexed native user mismatch")
				}
				if e = add(eid, user.Text); e != nil {
					return result, e
				}
			}
			for eid, row := range indexed {
				if row.Source == sid && !seen[eid] {
					return result, errors.New("OpenCode indexed user missing")
				}
			}
			continue
		}
		if s.Agent == "claude" {
			entry, ok := inventory[sid]
			if !ok || entry.Agent != "claude" || entry.SourcePath == "" || entry.NativeSessionID == "" {
				return result, errors.New("Claude source inventory incomplete")
			}
			stat, e := os.Stat(entry.SourcePath)
			if e != nil || !stat.Mode().IsRegular() {
				return result, errors.New("Claude source unavailable")
			}
			digest, e := fileDigest(entry.SourcePath)
			if e != nil || digest != s.Fingerprint {
				return result, errors.New("Claude source changed")
			}
			e = scanLines(entry.SourcePath, func(n int, line []byte) (bool, error) {
				eid := IdentityEvent(idKey, "claude", sid, "line:"+strconv.Itoa(n))
				if _, ok := indexed[eid]; !ok {
					return false, nil
				}
				var rec struct {
					Type        string          `json:"type"`
					SessionID   string          `json:"sessionId"`
					IsSidechain bool            `json:"isSidechain"`
					AgentID     json.RawMessage `json:"agentId"`
					Message     struct {
						Role    string          `json:"role"`
						Content json.RawMessage `json:"content"`
					} `json:"message"`
				}
				if json.Unmarshal(line, &rec) != nil || rec.Type != "user" || rec.SessionID != entry.NativeSessionID || rec.Message.Role != "" && rec.Message.Role != "user" {
					return false, errors.New("indexed Claude user identity mismatch")
				}
				var agentID string
				if len(rec.AgentID) > 0 && string(rec.AgentID) != "null" && json.Unmarshal(rec.AgentID, &agentID) != nil {
					return false, errors.New("indexed Claude delegated agent identity invalid")
				}
				if rec.IsSidechain || agentID != "" {
					return false, errors.New("indexed Claude delegated user rejected")
				}
				var content any
				if json.Unmarshal(rec.Message.Content, &content) != nil {
					return false, errors.New("indexed Claude message invalid")
				}
				text := attributionsource.ClaudeText(content)
				if text == "" {
					return false, errors.New("indexed Claude user text missing")
				}
				excerpt, err := attributionsource.RequestExcerpt(text)
				if err != nil || excerpt != indexed[eid].Request {
					return false, errors.New("indexed Claude request mismatch")
				}
				return false, add(eid, text)
			})
			if e != nil {
				return result, e
			}
			// Detect an append or edit between the initial digest and parsing.
			digest, e = fileDigest(entry.SourcePath)
			if e != nil || digest != s.Fingerprint {
				return result, errors.New("Claude source changed while reading")
			}
			continue
		}
		if s.Agent != "codex" {
			continue
		}
		entry, ok := inventory[sid]
		if !ok || entry.Agent != "codex" || entry.SourcePath == "" {
			counts["codex_missing_authorized_path"]++
			continue
		}
		stat, e := os.Stat(entry.SourcePath)
		if e != nil || !stat.Mode().IsRegular() {
			counts["codex_hash_failed"]++
			continue
		}
		digest, e := fileDigest(entry.SourcePath)
		if e != nil || digest != s.Fingerprint {
			counts["codex_hash_failed"]++
			continue
		}
		delegated := false
		e = scanLines(entry.SourcePath, func(_ int, line []byte) (bool, error) {
			var rec codexRecord
			if json.Unmarshal(line, &rec) != nil {
				return false, nil
			}
			if rec.Type == "session_meta" {
				delegated = rec.Payload.ParentThreadID != nil && rec.Payload.ParentThreadID != "" || isDelegate(rec.Payload.Source)
				return true, nil
			}
			return false, nil
		})
		if e != nil {
			return result, e
		}
		if delegated {
			counts["delegated_codex_sources_excluded"]++
			continue
		}
		e = scanLines(entry.SourcePath, func(n int, line []byte) (bool, error) {
			var rec codexRecord
			if json.Unmarshal(line, &rec) != nil {
				return false, nil
			}
			if rec.Type != "response_item" || rec.Payload.Type != "message" || rec.Payload.Role != "user" {
				return false, nil
			}
			eid := IdentityEvent(idKey, "codex", sid, "line:"+strconv.Itoa(n))
			if _, ok := indexed[eid]; !ok {
				return false, nil
			}
			parts := []string{}
			for _, v := range rec.Payload.Content {
				if v.Type == "input_text" {
					parts = append(parts, v.Text)
				}
			}
			return false, add(eid, strings.Join(parts, " "))
		})
		if e != nil {
			return result, e
		}
		if after, e := fileDigest(entry.SourcePath); e != nil || after != s.Fingerprint {
			return result, errors.New("Codex source changed while reading")
		}
	}
	// The live Hermes DB must remain read-only; Python's SQL cutoff and ordering
	// select the exact native direct-user rows, followed by indexed-ID matching.
	native := map[string]string{}
	hasHermes := false
	for sid, v := range inventory {
		if v.Agent == "hermes" {
			hasHermes = true
		}
		if v.Agent == "hermes" && v.NativeSessionID != "" {
			native[v.NativeSessionID] = sid
		}
	}
	if hasHermes && c.HermesState == "" {
		return result, errors.New("selected Hermes state mismatch")
	}
	if len(native) != 0 {
		state, e := openReadOnly(c.HermesState, immutableState && !c.HermesLive)
		if e != nil {
			return result, e
		}
		defer state.Close()
		if c.HermesLive {
			// A single SQLite read transaction pins one WAL snapshot for all
			// selected sessions and their date-bounded indexed message lookups.
			tx, err := state.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				return result, err
			}
			defer tx.Rollback()
			ids := make([]string, 0, len(native))
			for id := range native {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			hash := sha256.New()
			matched := map[string]bool{}
			for _, id := range ids {
				var origin sql.NullString
				var started float64
				err = tx.QueryRowContext(ctx, "select created_source,started_at from sessions where id=? and started_at<?", id, float64(until.UnixMilli())/1000).Scan(&origin, &started)
				if errors.Is(err, sql.ErrNoRows) {
					return result, errors.New("selected Hermes session missing")
				}
				if err != nil {
					return result, err
				}
				io.WriteString(hash, jsonString([]any{id, origin.String, origin.Valid, started})+"\n")
				// The session-id leading column uses idx_messages_session on
				// native Hermes; never scan all messages by timestamp.
				rows, queryErr := tx.QueryContext(ctx, "select id,timestamp,content from messages indexed by idx_messages_session where session_id=? and timestamp>=? and timestamp<? and role='user' and display_kind is null and coalesce(_compressed_summary,0)=0 order by timestamp,id", id, float64(cohort.UnixMilli())/1000, float64(until.UnixMilli())/1000)
				if queryErr != nil {
					return result, queryErr
				}
				for rows.Next() {
					var rowID int64
					var stamp float64
					var text sql.NullString
					if err = rows.Scan(&rowID, &stamp, &text); err != nil {
						break
					}
					sid := native[id]
					if sources[sid].Agent != "hermes" {
						continue
					}
					eid := IdentityEvent(idKey, "hermes", sid, "row:"+strconv.FormatInt(rowID, 10))
					if indexedRow, ok := indexed[eid]; ok {
						if indexedRow.Source != sid {
							err = errors.New("Hermes indexed source mismatch")
							break
						}
						excerpt, excerptErr := attributionsource.RequestExcerpt(text.String)
						if excerptErr != nil || indexedRow.Request != excerpt || indexedRow.UTC != time.Unix(int64(stamp), int64((stamp-float64(int64(stamp)))*1e9)).UTC().Format("2006-01-02T15:04:05.000Z") {
							err = errors.New("Hermes indexed user changed since source index")
							break
						}
						matched[eid] = true
						err = add(eid, text.String)
						if err != nil {
							break
						}
					}
				}
				if err == nil {
					err = rows.Err()
				}
				rows.Close()
				if err != nil {
					return result, err
				}
			}
			for eid, row := range indexed {
				if sources[row.Source].Agent == "hermes" && row.UTC >= cohort.UTC().Format("2006-01-02T15:04:05.000Z") && !matched[eid] {
					return result, errors.New("indexed Hermes user missing from live WAL snapshot")
				}
			}
			result.HermesInputFingerprint = hex.EncodeToString(hash.Sum(nil))
		} else {
			hermes, e := state.QueryContext(ctx, "select m.id,m.session_id,m.timestamp,m.content from messages m join sessions s on s.id=m.session_id where s.started_at<? and m.timestamp<? and m.role='user' and m.display_kind is null and coalesce(m._compressed_summary,0)=0 order by m.id", float64(until.UnixMilli())/1000, float64(until.UnixMilli())/1000)
			if e != nil {
				return result, e
			}
			for hermes.Next() {
				var id int64
				var session string
				var stamp float64
				var text sql.NullString
				if e = hermes.Scan(&id, &session, &stamp, &text); e != nil {
					break
				}
				sid := native[session]
				if sid == "" {
					continue
				}
				if _, ok := sources[sid]; !ok {
					continue
				}
				eid := IdentityEvent(idKey, "hermes", sid, "row:"+strconv.FormatInt(id, 10))
				if _, ok := indexed[eid]; ok {
					e = add(eid, text.String)
					if e != nil {
						break
					}
				}
			}
			if e == nil {
				e = hermes.Err()
			}
			hermes.Close()
			if e != nil {
				return result, e
			}
		}
	}
	// Python's last pass selects sorted lineage/time/event and the last four
	// previous records, then retains up to two within 72 hours.
	type previous struct {
		utc   time.Time
		alias string
	}
	history := map[string][]previous{}
	ordered, e := out.QueryContext(ctx, "select event_alias,logical_alias,utc from segments order by logical_alias,utc,event_alias")
	if e != nil {
		return result, e
	}
	type entry struct{ alias, logical, utc string }
	batch := []entry{}
	for ordered.Next() {
		var v entry
		if e = ordered.Scan(&v.alias, &v.logical, &v.utc); e != nil {
			break
		}
		batch = append(batch, v)
	}
	if e == nil {
		e = ordered.Err()
	}
	ordered.Close()
	if e != nil {
		return result, e
	}
	update, e := out.PrepareContext(ctx, "update segments set prior_events_json=? where event_alias=?")
	if e != nil {
		return result, e
	}
	defer update.Close()
	for _, v := range batch {
		stamp, e := pyTime(v.utc)
		if e != nil {
			return result, e
		}
		prior := history[v.logical]
		start := len(prior) - 4
		if start < 0 {
			start = 0
		}
		near := []string{}
		for _, p := range prior[start:] {
			elapsed := stamp.Sub(p.utc)
			if elapsed >= 0 && elapsed <= 72*time.Hour {
				near = append(near, p.alias)
			}
		}
		if len(near) > 2 {
			near = near[len(near)-2:]
		}
		if _, e = update.ExecContext(ctx, jsonString(near), v.alias); e != nil {
			return result, e
		}
		history[v.logical] = append(prior, previous{stamp, v.alias})
	}
	if e = out.Commit(); e != nil {
		return result, e
	}
	if _, e = db.ExecContext(ctx, "pragma optimize"); e != nil {
		return result, e
	}
	if e = db.Close(); e != nil {
		return result, e
	}
	if e = os.Chmod(c.Output, 0600); e != nil {
		return result, e
	}
	complete = true
	return result, nil
}
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ProjectInstruction shares the canonical corpus redaction and chunk boundaries.
func ProjectInstruction(body string) (string, error) {
	text := attributionsource.Instruction(body)
	if matches(synthetic, text) {
		return "", nil
	}
	_, _, parts, _, err := canonicalParts(text)
	return strings.Join(parts, " "), err
}
func canonicalParts(text string) (string, map[string]int, []string, bool, error) {
	clean, r := Redact(text)
	if r["redaction_engine_error"] != 0 {
		return "", nil, nil, false, errors.New("corpus redaction engine failed; partial output removed")
	}
	chunks, partial := Chunks(clean, len(clean), 650)
	parts := []string{}
	for _, p := range chunks {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return clean, r, parts, partial, nil
}
