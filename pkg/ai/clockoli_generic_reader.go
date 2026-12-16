package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	MaxGenericBytes   int64 = 192 << 20
	maxGenericEvents        = 20000
	maxGenericRecords       = 200000
	maxGenericText          = 8 << 20
)

type GenericRead struct {
	Events              []GenericEvent
	Cursor              ClockoliJSONLCursor
	Appended, Unchanged bool
	Records             int
	HashedBytes         int64
}

// Use the MVP physical identity in addition to bytes. A checkpoint can move
// content between the WAL and the main file without changing logical rows.
func (g GenericSource) image(ctx context.Context, includeWAL bool) (ClockoliJSONLCursor, int64, error) {
	var c ClockoliJSONLCursor
	h := sha256.New()
	var n int64
	paths := []string{g.path}
	if includeWAL {
		paths = append(paths, g.path+"-wal")
	}
	for i, p := range paths {
		if _, e := os.Lstat(p); i > 0 && errors.Is(e, os.ErrNotExist) {
			continue
		}
		if !canonicalNative(p, false) || ctx.Err() != nil {
			return c, n, errGenericObservation
		}
		f, e := openClockoliSource(p)
		if e != nil {
			return c, n, errGenericObservation
		}
		defer f.Close()
		st, e := f.Stat()
		if e != nil || st.Size() > MaxGenericBytes-n {
			return c, n, errGenericObservation
		}
		id, e := clockoliJSONLFileID(f, st)
		if e != nil || id == "" {
			return c, n, errGenericObservation
		}
		if i == 0 {
			c.SourceID = fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
			c.SourceSize = st.Size()
			c.Offset = st.Size()
		}
		fmt.Fprintf(h, "%q/%d/", id, st.Size())
		if _, e = io.CopyN(h, f, st.Size()); e != nil {
			return c, n, errGenericObservation
		}
		n += st.Size()
	}
	c.PrefixSHA256 = hex.EncodeToString(h.Sum(nil))
	return c, n, nil
}
func (g GenericSource) snapshot(ctx context.Context, p genericAIProvider) error {
	f, e := openClockoliSource(g.path)
	if e != nil {
		return e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return e
	}
	id, e := clockoliJSONLFileID(f, st)
	if e != nil {
		return e
	}
	db, e := openAISQLiteDB(ctx, g.path)
	if e != nil {
		return e
	}
	defer db.Close()
	conn, e := db.Conn(ctx)
	if e != nil {
		return e
	}
	defer conn.Close()
	if e = conn.Raw(func(c any) error { return openCodeSQLiteOpenedMainFileMatches(c, id) }); e != nil {
		return e
	}
	tx, e := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, spec := range []struct{ table, q string }{
		{"sessions", "SELECT id,parent_session_id,channel FROM sessions ORDER BY id"},
		{"messages", "SELECT id,session_id,role,CASE WHEN role='user' THEN CASE WHEN length(CAST(parts AS blob))<=10485760 THEN parts END ELSE '[]' END AS parts,model,created_at,is_summary_message FROM messages WHERE role IN ('user','assistant') ORDER BY created_at,id"},
	} {
		var count int
		if e := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name=? AND sql NOT LIKE 'CREATE VIRTUAL%'", spec.table).Scan(&count); e != nil || count != 1 {
			return errGenericObservation
		}
		rows, e := tx.QueryContext(ctx, spec.q)
		if e != nil {
			return e
		}
		cols, e := rows.Columns()
		if e != nil {
			rows.Close()
			return e
		}
		for rows.Next() {
			m, e := genericAISQLiteRawRow(ctx, rows, cols)
			if e == nil {
				_, e = genericAISQLiteRowHeartbeats(p, g.path, spec.table, m, false, nil)
			}
			if e != nil {
				rows.Close()
				return e
			}
		}
		if e = rows.Err(); e != nil {
			return e
		}
		rows.Close()
	}
	return tx.Commit()
}

// Read only a source returned by DiscoverGeneric. The caller must authenticate
// the whole prior cursor including authorization dependencies before reuse.
func (g GenericSource) Read(ctx context.Context, prior ClockoliJSONLCursor) (GenericRead, error) {
	return g.read(ctx, prior, false, true)
}

// ReplayVerified reconstructs the exact input set for an offline review
// after a complete authenticated scan. Never use this for collecting new
// observations. Rehash every byte, including events we need not decode.
func (g GenericSource) ReplayVerified(ctx context.Context, verified ClockoliJSONLCursor) (GenericRead, error) {
	if verified.SourceID == "" || verified.Offset != verified.SourceSize {
		return GenericRead{}, errGenericObservation
	}
	out, e := g.read(ctx, ClockoliJSONLCursor{}, true, false)
	if e != nil || out.Cursor != verified {
		return GenericRead{}, errGenericObservation
	}
	return out, nil
}

// The active wire profile selects by literal message type. A record
// lacking every selector cannot contribute an event. Escapes, catch-all
// rules, metadata and unknown profiles always take the ordinary path.
func matchesWireSelector(b []byte, p genericProfile) bool {
	if len(p.Sources) != 1 || p.Sources[0].Kind != "message.type" || bytes.IndexByte(b, '\\') >= 0 || bytes.Contains(b, []byte("metadata")) {
		return true
	}
	for _, rule := range p.Sources[0].Rules {
		if rule.When == "" || bytes.Contains(b, []byte(rule.When)) {
			return true
		}
	}
	return false
}

func (g GenericSource) read(ctx context.Context, prior ClockoliJSONLCursor, replay, retry bool) (GenericRead, error) {
	var out GenericRead
	profile, e := selectedProfile(g.provider)
	if e != nil || !canonicalNative(g.path, false) {
		return out, errGenericObservation
	}
	info, e := os.Stat(g.path)
	if e != nil || info.Size() > MaxGenericBytes {
		return out, errGenericObservation
	}
	observer := &profileObserver{profile: profile, header: map[string]string{}}
	var pos int64
	var textBytes int
	var resume bool
	watch := &genericObservation{}
	watch.accept = func(table string, m map[string]any) error {
		out.Records++
		if out.Records > maxGenericRecords || ctx.Err() != nil {
			return errGenericObservation
		}
		before := len(observer.events)
		if g.format == "json" {
			if m["type"] != "say" && m["type"] != "ask" {
				return errGenericObservation
			}
			if m["type"] == "ask" {
				resume = (m["ask"] == "resume_task" || m["ask"] == "resume_completed_task") && m["partial"] != true && !profileBlocked(m)
				return nil
			}
		}
		// Modern wire files start with a protocol header. A header
		// anywhere else is neither a new event nor a safe continuation.
		if g.format == "jsonl" && m["type"] == "metadata" {
			if pos != 0 || m["message"] != nil {
				return errGenericObservation
			}
			switch m["protocol_version"] {
			case "1.1", "1.2", "1.3", "1.4", "1.5", "1.6", "1.7", "1.8", "1.9", "1.10":
				return nil
			default:
				return errGenericObservation
			}
		}
		if g.format == "jsonl" && field("message.type").str(m) == "" {
			return errGenericObservation
		}
		observer.observe(g.path, table, field("id").str(m), pos, m, nil)
		if len(observer.events) > before {
			r := &observer.events[before]
			if g.format == "json" && resume && r.Kind == "user_feedback" {
				r.Facts["response"] = "resume"
			}
			if r.Session == "" || table != "" && (r.ID == "" || r.Invalid) || len(r.Text) > 256<<10 {
				return errGenericObservation
			}
			textBytes += len(r.Text) + len(r.ID) + len(r.Session) + len(r.Model) + len(r.Parent) + len(r.Channel)
			if textBytes > maxGenericText || len(observer.events) > maxGenericEvents {
				return errGenericObservation
			}
		}
		resume = false
		return nil
	}
	var retryAt ClockoliJSONLCursor
	watch.scan = func(ctx context.Context, p genericAIProvider) error {
		if g.format == "jsonl" {
			if !p.fileNames["wire.jsonl"] {
				return errGenericObservation
			}
			result, e := readClockoliJSONLSourceWithBudget(ctx, g.path, prior, func(offset int64, reset bool, b []byte) error {
				if replay && offset > 0 && !matchesWireSelector(b, profile) {
					return nil
				}
				pos = offset
				var m map[string]any
				if json.Unmarshal(b, &m) != nil || m == nil {
					return errGenericObservation
				}
				watch.decode(m)
				return watch.err
			}, clockoliJSONLBudget{Records: maxGenericRecords, Bytes: MaxGenericBytes})
			if e != nil || result.Partial || result.Cursor.Offset != result.Cursor.SourceSize {
				return errGenericObservation
			}
			out.Cursor = result.Cursor
			// The strict reader hashes the committed prefix plus suffix and
			// revalidates the entire consumed image again before release.
			out.HashedBytes = 2 * result.Cursor.Offset
			if result.Reset && prior.SourceID == result.Cursor.SourceID && prior.SourceSize <= result.Cursor.SourceSize {
				out.HashedBytes += prior.Offset
			}
			out.Appended = !result.Reset && prior.SourceID != "" && prior.Offset > 0
			out.Unchanged = out.Appended && out.Cursor == prior
			return nil
		}
		missingWAL := false
		if retry && g.format == "sqlite" {
			_, statErr := os.Lstat(g.path + "-wal")
			missingWAL = os.IsNotExist(statErr)
		}
		c, n, e := g.image(ctx, g.format == "sqlite")
		out.HashedBytes += n
		if e != nil {
			return e
		}
		out.Cursor = c
		if c == prior {
			out.Unchanged = true
			return nil
		}
		switch g.format {
		case "sqlite":
			if len(p.sqliteRoots) == 0 {
				return errGenericObservation
			}
			if e = g.snapshot(ctx, p); e != nil {
				return e
			}
		case "json":
			if !p.fileNames["ui_messages.json"] {
				return errGenericObservation
			}
			f, e := openClockoliSource(g.path)
			if e != nil {
				return e
			}
			defer f.Close()
			// Refill only the per-record budget. Decoder lookahead may
			// include part of the next row, so also check exact offsets.
			limited := &io.LimitedReader{R: f, N: maxTranscriptLineSize}
			d := json.NewDecoder(limited)
			if start, e := d.Token(); e != nil || start != json.Delim('[') {
				return errGenericObservation
			}
			for d.More() {
				start := d.InputOffset()
				limited.N = maxTranscriptLineSize
				var m map[string]any
				if e = d.Decode(&m); e != nil || m == nil || d.InputOffset()-start > maxTranscriptLineSize {
					return errGenericObservation
				}
				watch.decode(m)
				if watch.err != nil {
					return watch.err
				}
				pos++
				limited.N = maxTranscriptLineSize
			}
			if end, e := d.Token(); e != nil || end != json.Delim(']') || d.Decode(new(any)) != io.EOF || limited.N == 0 {
				return errGenericObservation
			}
		default:
			return errGenericObservation
		}
		after, n, e := g.image(ctx, g.format == "sqlite")
		out.HashedBytes += n
		// A first read of a closed WAL-mode database can create an
		// empty WAL. Do not accept the mismatched image. Require the same
		// main file and repeat one complete verified transaction instead.
		if missingWAL && e == nil && after != c && after.SourceID == c.SourceID {
			if info, err := os.Lstat(g.path + "-wal"); err == nil && info.Mode().IsRegular() && info.Size() == 0 {
				check, bytesRead, err := g.image(ctx, false)
				out.HashedBytes += bytesRead
				if err == nil && check == c {
					retryAt = after
				}
			}
		}
		if e != nil || after != c {
			return errGenericObservation
		}
		return nil
	}
	_, e = profile.Parser.Parse(context.WithValue(ctx, genericObservationKey{}, watch))
	if retryAt.SourceID != "" {
		second, err := g.read(ctx, ClockoliJSONLCursor{}, false, false)
		if err != nil || second.Cursor != retryAt {
			return GenericRead{}, errGenericObservation
		}
		second.Records += out.Records
		second.HashedBytes += out.HashedBytes
		return second, nil
	}
	if e != nil || watch.err != nil || out.Cursor.SourceID == "" {
		return GenericRead{}, errGenericObservation
	}
	out.Events, e = observer.finish()
	if e != nil || g.classify(out.Events) != nil {
		return GenericRead{}, errGenericObservation
	}
	return out, nil
}

// Preserve native IDs. UI timestamps are mutable-document keys, never
// evidence of elapsed time. Duplicate keys must fail closed.
func (r GenericEvent) NativeKey() string {
	if r.ID != "" {
		return strings.Join([]string{r.Table, r.Kind, r.ID}, "\x00")
	}
	if r.Counter == "request-image" || r.Kind == "api_req_started" || r.Kind == "text" || r.Kind == "user_feedback" {
		if r.At.IsZero() {
			return ""
		}
		return fmt.Sprintf("%s/%d", r.Kind, r.At.UnixMilli())
	}
	return r.Coordinate()
}
