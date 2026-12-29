package strategyd

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/Clockoli/cli/internal/hermesinput"
)

type message struct {
	id                    int64
	at                    float64
	uid, role, body, call string
	calls                 []string
	anchor, eligible      bool
	fingerprint           [32]byte
}
type thread struct {
	id, parent, source, creator, title, reason string
	start                                      float64
	end                                        sql.NullFloat64
	rewind                                     int
	explicitFork                               bool
	rows                                       []*message
	processes                                  map[string]int64
}

func (m *message) identify(blob string) {
	data := m.body
	if m.role == "tool" && m.call != "" {
		data = m.call
		m.anchor = true
	}
	if m.role == "assistant" {
		m.anchor = data != "" || blob != ""
		if blob != "" {
			data = blob
			var calls []struct {
				Call string `json:"call_id"`
				ID   string
			}
			if json.Unmarshal([]byte(blob), &calls) == nil && len(calls) > 0 {
				var ids []string
				for _, c := range calls {
					m.calls = append(m.calls, c.Call, c.ID)
					id := c.Call
					if id == "" {
						id = c.ID
					}
					if id != "" {
						ids = append(ids, id)
					}
				}
				if len(ids) == len(calls) {
					data = string(encode(ids))
				}
			}
		}
	}
	if data == "" {
		data = fmt.Sprint("empty:", m.id)
	}
	m.fingerprint = sha256.Sum256([]byte(m.role + "\x00" + data))
}

// Ordered longest contiguous blocks, with earliest-parent then earliest-
// child tie breaking. Isolated user text never establishes a legacy copy.
func carried(parent, child []*message, born float64, copies map[int64]int64) {
	type stable struct {
		uid  string
		at   float64
		hash [32]byte
	}
	keys := map[stable]int64{}
	for _, m := range parent {
		if m.uid != "" {
			keys[stable{m.uid, m.at, m.fingerprint}] = m.id
		}
	}
	var prefix []*message
	for _, m := range child {
		if m.at < born {
			if id := keys[stable{m.uid, m.at, m.fingerprint}]; id != 0 {
				copies[m.id] = id
			}
			continue
		}
		if len(prefix) > 0 && m.at-prefix[len(prefix)-1].at >= .25 {
			break
		}
		prefix = append(prefix, m)
	}
	index := map[[32]byte][]int{}
	for j, m := range prefix {
		index[m.fingerprint] = append(index[m.fingerprint], j)
	}
	var match func(int, int, int, int)
	match = func(lo, hi, left, right int) {
		if lo >= hi || left >= right {
			return
		}
		a, b, n := 0, 0, 0
		prev := map[int]int{}
		for i := lo; i < hi; i++ {
			next := map[int]int{}
			for _, j := range index[parent[i].fingerprint] {
				if j < left || j >= right {
					continue
				}
				k := prev[j-1] + 1
				next[j] = k
				if k > n {
					a, b, n = i-k+1, j-k+1, k
				}
			}
			prev = next
		}
		if n == 0 {
			return
		}
		if slices.ContainsFunc(prefix[b:b+n], func(m *message) bool { return m.anchor }) {
			for k, m := range prefix[b : b+n] {
				if m.role == "user" {
					copies[m.id] = parent[a+k].id
				}
			}
		}
		match(lo, a, left, b)
		match(a+n, hi, b+n, right)
	}
	match(0, len(parent), 0, len(prefix))
	if len(parent) > 0 && len(prefix) >= 3 {
		last := parent[len(parent)-1]
		if last.role == "user" && last.fingerprint == prefix[0].fingerprint && last.at <= born && prefix[1].role == "assistant" && prefix[2].role == "tool" && prefix[2].call != "" && slices.Contains(prefix[1].calls, prefix[2].call) && prefix[2].at-prefix[0].at < .1 {
			copies[prefix[0].id] = last.id
		}
	}
}

var process = regexp.MustCompile(`^\[IMPORTANT: Background process (proc_[\w-]+) (?:completed|exited|terminated|matched watch pattern)\b[^\n]*\nCommand: `)

func notice(m *message, chain []*thread) bool {
	for _, p := range []string{"[CONTEXT COMPACTION — REFERENCE ONLY]", "[ASYNC DELEGATION BATCH COMPLETE — ", "[Your active task list was preserved across context"} {
		if strings.HasPrefix(m.body, p) {
			return true
		}
	}
	if x := process.FindStringSubmatch(m.body); x != nil && (strings.Contains(m.body, "\nOutput:") || strings.Contains(m.body, "\nMatched output:")) {
		for _, s := range chain {
			if id := s.processes[x[1]]; id != 0 && id < m.id {
				return true
			}
		}
	}
	return false
}

func readThreads(ctx context.Context, db hermesinput.Reader, hi float64, selected []string) ([]*thread, error) {
	const sessionColumns = `id,coalesce(parent_session_id,''),source,coalesce(created_source,''),coalesce(title,''),coalesce(end_reason,''),started_at,ended_at,coalesce(rewind_count,0)`
	fork, err := hermesinput.ExplicitForkSQL(ctx, db, "")
	if err != nil {
		return nil, err
	}
	columns := sessionColumns + "," + fork
	query := `select ` + columns + ` from sessions where started_at<? order by started_at`
	args := []any{hi}
	if len(selected) != 0 {
		// Following native parent links requires only indexed session lookups.
		// The full retrospective call retains its original query and ordering.
		closure := map[string]bool{}
		for _, id := range selected {
			if id == "" {
				return nil, errors.New("empty selected Hermes session")
			}
			for id != "" && !closure[id] {
				closure[id] = true
				var parent sql.NullString
				var explicit bool
				if err := db.QueryRowContext(ctx, `select parent_session_id,`+fork+` from sessions where id=? and started_at<?`, id, hi).Scan(&parent, &explicit); err != nil {
					return nil, fmt.Errorf("selected Hermes lineage unavailable: %w", err)
				}
				if explicit {
					break
				}
				id = parent.String
			}
		}
		ids := make([]string, 0, len(closure))
		for id := range closure {
			ids = append(ids, id)
		}
		if len(ids) > 900 {
			return nil, errors.New("selected Hermes lineage exceeds SQL bind limit")
		}
		slices.Sort(ids)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		query = `select ` + columns + ` from sessions where started_at<? and id in (` + placeholders + `) order by started_at`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []*thread
	by := map[string]*thread{}
	for rows.Next() {
		s := &thread{processes: map[string]int64{}}
		if err = rows.Scan(&s.id, &s.parent, &s.source, &s.creator, &s.title, &s.reason, &s.start, &s.end, &s.rewind, &s.explicitFork); err != nil {
			return nil, err
		}
		if (s.source == "local" || s.source == "cli" || s.source == "tui") && (s.creator == "" || s.creator == "tui" || s.creator == "unknown") {
			by[s.id] = s
			list = append(list, s)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range selected {
		if by[id] == nil {
			return nil, errors.New("selected Hermes session is not a direct native thread")
		}
	}
	messageQuery := `select id,session_id,role,coalesce(message_uid,''),timestamp,coalesce(content,''),coalesce(tool_call_id,''),coalesce(tool_calls,''),display_kind is null and coalesce(_compressed_summary,0)=0 from messages where timestamp<? order by id`
	messageArgs := []any{hi}
	if len(selected) != 0 {
		ids := make([]string, 0, len(by))
		for id := range by {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		if len(ids) == 0 {
			return list, nil
		}
		messageQuery = `select id,session_id,role,coalesce(message_uid,''),timestamp,coalesce(content,''),coalesce(tool_call_id,''),coalesce(tool_calls,''),display_kind is null and coalesce(_compressed_summary,0)=0 from messages where timestamp<? and session_id in (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `) order by id`
		for _, id := range ids {
			messageArgs = append(messageArgs, id)
		}
	}
	msgs, err := db.QueryContext(ctx, messageQuery, messageArgs...)
	if err != nil {
		return nil, err
	}
	defer msgs.Close()
	for msgs.Next() {
		var sid, blob string
		m := new(message)
		if err = msgs.Scan(&m.id, &sid, &m.role, &m.uid, &m.at, &m.body, &m.call, &blob, &m.eligible); err != nil {
			return nil, err
		}
		s := by[sid]
		if s == nil {
			continue
		}
		m.identify(blob)
		if m.role == "tool" && strings.Contains(m.body, "proc_") {
			var r struct {
				ID string `json:"session_id"`
			}
			if json.Unmarshal([]byte(m.body), &r) == nil && strings.HasPrefix(r.ID, "proc_") && s.processes[r.ID] == 0 {
				s.processes[r.ID] = m.id
			}
		}
		if m.role != "user" {
			m.body = ""
		}
		s.rows = append(s.rows, m)
	}
	return list, msgs.Err()
}

type HermesTurn struct {
	Event
	UID   string
	Steer bool
}

func Hermes(ctx context.Context, db *sql.DB, history io.Reader, lo, start, hi float64) ([]HermesTurn, error) {
	return hermes(ctx, db, history, lo, start, hi, nil)
}

// HermesSelected runs the frozen reconstruction on selected native sessions
// and their native ancestors. It never scans unrelated session transcripts.
func HermesSelected(ctx context.Context, db hermesinput.Reader, history io.Reader, lo, start, hi float64, selected []string) ([]HermesTurn, error) {
	if len(selected) == 0 || len(selected) > 512 {
		return nil, errors.New("invalid selected Hermes sessions")
	}
	return hermes(ctx, db, history, lo, start, hi, selected)
}

func hermes(ctx context.Context, db hermesinput.Reader, history io.Reader, lo, start, hi float64, selected []string) ([]HermesTurn, error) {
	threads, err := readThreads(ctx, db, hi, selected)
	if err != nil {
		return nil, err
	}
	steers, err := hermesinput.Steering(ctx, db, history, lo, hi)
	if err != nil {
		return nil, err
	}
	steering := map[int64]string{}
	for _, s := range steers {
		steering[s.ID] = s.Text
	}
	by := map[string]*thread{}
	copies := map[int64]int64{}
	titles := map[string][]string{}
	for _, s := range threads {
		by[s.id] = s
	}
	chains := map[string][]*thread{}
	for _, s := range threads {
		chain := []*thread{s}
		for c := s; ; {
			p := by[c.parent]
			if p == nil || c.explicitFork || p.reason != "compression" || p.start > c.start || p.rewind != 0 || c.rewind != 0 {
				break
			}
			if slices.Contains(chain, p) {
				return nil, errors.New("cyclic compression")
			}
			// Grouping uses explicit compression ancestry. Suppressing a physical copy requires the stronger handoff proof.
			if c == s && p.source == c.source && p.end.Valid && p.end.Float64 <= c.start+1 {
				carried(p.rows, c.rows, c.start, copies)
			}
			chain = append(chain, p)
			c = p
		}
		chains[s.id] = chain
		root := chain[len(chain)-1].id
		if title := Clean(s.title); title != "" && !slices.Contains(titles[root], title) {
			titles[root] = append(titles[root], title)
		}
	}
	// Resolve carried copies transitively. Never drop the sole in-window
	// representative of an admitted physical instruction.
	var result []HermesTurn
	required := map[int64]bool{}
	present := map[int64]bool{}
	times := map[int64]float64{}
	seen := map[string]bool{}
	for _, s := range threads {
		chain := chains[s.id]
		root := chain[len(chain)-1].id
		var deliveries map[int64]bool
		if s.creator == "unknown" {
			deliveries, err = hermesinput.Deliveries(ctx, db, s.id, lo, hi)
			if err != nil {
				return nil, err
			}
		}
		for _, m := range s.rows {
			times[m.id] = m.at
			if m.role != "user" || m.at < lo || s.explicitFork && m.at < s.start || notice(m, chain) || s.creator == "unknown" && !deliveries[m.id] {
				continue
			}
			body, steer := steering[m.id]
			if !steer {
				if !m.eligible {
					continue
				}
				body = m.body
			}
			if parent := copies[m.id]; parent != 0 {
				for n := 0; copies[parent] != 0; n++ {
					if n >= len(copies) {
						return nil, errors.New("cyclic restored instruction")
					}
					parent = copies[parent]
				}
				required[parent] = true
				continue
			}
			if m.uid != "" {
				k := root + "\x00" + m.uid
				if seen[k] {
					continue
				}
				seen[k] = true
			}
			if m.at < start {
				body = strings.TrimSpace(body)
			}
			present[m.id] = true
			result = append(result, HermesTurn{Event{Agent: "hermes", Root: root, Session: s.id, Text: body, At: int64(m.at * 1000), Ordinal: m.id, Supplemental: steer || s.creator == "unknown", Titles: titles[root]}, m.uid, steer})
		}
	}
	for id := range required {
		if times[id] >= start && !present[id] {
			return nil, errors.New("restored instruction lacks native owner")
		}
	}
	return result, nil
}
