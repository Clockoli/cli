package attributionsource

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// hermesLive reads only mapped native sessions and their bounded user messages.
// One read transaction pins the WAL snapshot across metadata and message reads.
func (b *builder) hermesLive(ctx context.Context, state *sql.DB, lookup map[string]string, start time.Time) error {
	state.SetMaxOpenConns(1)
	tx, err := state.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	index, err := hermesLiveMessageIndex(ctx, tx)
	if err != nil {
		return err
	}
	// Force the verified index; never silently fall back to a whole messages scan.
	quotedIndex := `"` + strings.ReplaceAll(index, `"`, `""`) + `"`
	type session struct {
		id                                           string
		start, end, title, cwd, repo, branch, parent any
	}
	sessions := map[string]session{}
	parents := map[string]string{}
	var load func(string) error
	load = func(id string) error {
		if id == "" {
			return nil
		}
		if _, ok := parents[id]; ok {
			return nil
		}
		// Mark before recursion so a malformed parent cycle cannot loop.
		parents[id] = ""
		var s session
		s.id = id
		err := tx.QueryRowContext(ctx, `SELECT started_at,ended_at,title,cwd,git_repo_root,git_branch,parent_session_id FROM sessions WHERE id=?`, id).Scan(&s.start, &s.end, &s.title, &s.cwd, &s.repo, &s.branch, &s.parent)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		sessions[id] = s
		if p, ok := s.parent.(string); ok && p != "" {
			parents[id] = p
			return load(p)
		}
		return nil
	}
	ids := make([]string, 0, len(lookup))
	for id := range lookup {
		if id == "" {
			return errors.New("Hermes native session ID required")
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err = load(id); err != nil {
			return err
		}
	}
	root := func(id string) string {
		seen := map[string]bool{}
		for {
			p := parents[id]
			if p == "" || seen[id] {
				return id
			}
			if _, ok := sessions[p]; !ok {
				return id
			}
			seen[id] = true
			id = p
		}
	}
	type message struct {
		id                  int64
		session, uid, stamp string
		text                any
	}
	selected := map[string]bool{}
	messages := []message{}
	lower := float64(start.UnixMilli()) / 1000
	upper := float64(b.cutoff.UnixMilli()) / 1000
	for _, id := range ids {
		if _, ok := sessions[id]; !ok {
			continue
		}
		rows, e := tx.QueryContext(ctx, `SELECT id,timestamp,content,message_uid FROM messages INDEXED BY `+quotedIndex+` WHERE session_id=? AND timestamp>=? AND timestamp<? AND role='user' AND display_kind IS NULL AND coalesce(_compressed_summary,0)=0 ORDER BY id`, id, lower, upper)
		if e != nil {
			return e
		}
		for rows.Next() {
			var m message
			var timestamp any
			var uid sql.NullString
			if e = rows.Scan(&m.id, &timestamp, &m.text, &uid); e != nil {
				break
			}
			m.session = id
			m.uid = uid.String
			m.stamp = stampBefore(timestamp, b.cutoff)
			if ts, ok := timestamp.(float64); ok {
				// Use the collector's truncation rather than rounding an event up
				// across a millisecond boundary.
				m.stamp = time.Unix(int64(ts), int64((ts-float64(int64(ts)))*1e9)).UTC().Format("2006-01-02T15:04:05.000Z")
			}
			if m.stamp == "" {
				continue
			}
			selected[id] = true
			messages = append(messages, m)
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return e
		}
	}
	// Preserve frozen source ID aliases and global row-id order for inherited-copy
	// classification, even when messages from parent and child interleave.
	for _, id := range ids {
		if !selected[id] {
			continue
		}
		s := sessions[id]
		sid := lookup[id]
		rid := lookup[root(id)]
		if rid == "" {
			rid = sourceID(b.key, "hermes", root(id))
		}
		var pid any
		if p, ok := s.parent.(string); ok && p != "" {
			pid = null(lookup[p])
		}
		branch, e := gitBranch(s.branch, b.result.Counts, b.result.Redactions)
		if e != nil {
			return e
		}
		fingerprint := digest([]byte(pyString(s.start) + "|" + pyString(s.end) + "|" + pyString(s.title) + "|" + pyString(s.parent)))
		ended := ""
		if s.end != nil {
			ended = stampBefore(s.end, b.cutoff)
		}
		if err = b.source(sid, "hermes", stampBefore(s.start, b.cutoff), ended, b.hermesTitle(s.start, s.title), first(repository(s.repo), repository(s.cwd)), branch, rid, pid, fingerprint); err != nil {
			return err
		}
	}
	sort.Slice(messages, func(i, j int) bool { return messages[i].id < messages[j].id })
	seen := map[string]map[string]bool{}
	for _, m := range messages {
		rid := lookup[root(m.session)]
		if rid == "" {
			rid = sourceID(b.key, "hermes", root(m.session))
		}
		if seen[rid] == nil {
			seen[rid] = map[string]bool{}
		}
		if err = b.request(lookup[m.session], "hermes", fmt.Sprintf("row:%d", m.id), m.stamp, "hermes.direct_user", m.text, m.uid, seen[rid]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Select a persisted index with a time bound. Both supported shapes avoid a
// whole-database scan: (session_id,timestamp) or timestamp-leading.
func hermesLiveMessageIndex(ctx context.Context, tx *sql.Tx) (string, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA index_list('messages')`)
	if err != nil {
		return "", err
	}
	var names []string
	for rows.Next() {
		var seq, unique, partial int
		var name, origin string
		if err = rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			break
		}
		if partial == 0 {
			names = append(names, name)
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return "", err
	}
	for _, name := range names {
		escaped := strings.ReplaceAll(name, "'", "''")
		cols, e := tx.QueryContext(ctx, "PRAGMA index_info('"+escaped+"')")
		if e != nil {
			return "", e
		}
		var ordered []string
		for cols.Next() {
			var seq, cid int
			var col sql.NullString
			if e = cols.Scan(&seq, &cid, &col); e != nil {
				break
			}
			ordered = append(ordered, col.String)
		}
		if e == nil {
			e = cols.Err()
		}
		cols.Close()
		if e != nil {
			return "", e
		}
		if len(ordered) > 1 && ordered[0] == "session_id" && ordered[1] == "timestamp" {
			return name, nil
		}
	}
	for _, name := range names {
		escaped := strings.ReplaceAll(name, "'", "''")
		cols, e := tx.QueryContext(ctx, "PRAGMA index_info('"+escaped+"')")
		if e != nil {
			return "", e
		}
		var first string
		if cols.Next() {
			var seq, cid int
			var col sql.NullString
			e = cols.Scan(&seq, &cid, &col)
			first = col.String
		}
		if e == nil {
			e = cols.Err()
		}
		cols.Close()
		if e != nil {
			return "", e
		}
		if first == "timestamp" {
			return name, nil
		}
	}
	return "", errors.New("HermesLive requires a messages (session_id,timestamp) or timestamp-leading index")
}
