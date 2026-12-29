// Package attributionsource reproduces the frozen, reference-blind Python source index.
// It only opens explicitly named private inputs and creates new private SQLite outputs.
package attributionsource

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
	"github.com/Clockoli/cli/pkg/ai"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionprivacy"
	"github.com/dlclark/regexp2"
	_ "modernc.org/sqlite"
)

// Config does not discover source files, Gold references, or tasks. Output and
// TitlesOutput must not exist. The identity key and source-map remain private.
type Config struct {
	Generic                                                              []GenericSegment
	SourceMap, IdentityKey, HermesState, Output, TitlesOutput, CutoffUTC string
	// HermesLive opts into a bounded, WAL-visible read transaction on HermesState.
	// The frozen/offline path remains the default.
	HermesLive     bool
	CohortStartUTC string
}
type Entry struct {
	Agent           string             `json:"agent"`
	SourcePath      string             `json:"source_path"`
	NativeSessionID string             `json:"native_session_id"`
	Prefix          *ai.CommittedJSONL `json:"-"`
}
type Result struct{ Counts, Redactions map[string]int }

func effectiveCutoff(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || !(strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "+00:00")) || !t.Equal(t.Truncate(time.Millisecond)) {
		return time.Time{}, fmt.Errorf("invalid UTC millisecond cutoff %q", s)
	}
	return t.UTC(), nil
}

const schema = `PRAGMA journal_mode=DELETE; PRAGMA synchronous=NORMAL;
CREATE TABLE sources (source_id TEXT PRIMARY KEY,agent TEXT NOT NULL,started_utc TEXT,ended_utc TEXT,title TEXT,title_missing INTEGER NOT NULL,repository TEXT,branch TEXT,lineage_id TEXT,parent_id TEXT,source_fingerprint TEXT NOT NULL);
CREATE TABLE segments (segment_id TEXT PRIMARY KEY,source_id TEXT NOT NULL,utc TEXT NOT NULL,origin TEXT NOT NULL,request TEXT NOT NULL,issue_refs TEXT NOT NULL,inherited_copy INTEGER NOT NULL DEFAULT 0,FOREIGN KEY(source_id) REFERENCES sources(source_id));
CREATE INDEX seg_source_time ON segments(source_id,utc);CREATE INDEX source_lineage ON sources(lineage_id);
CREATE VIRTUAL TABLE fulltext USING fts5(title,request,source_id UNINDEXED,segment_id UNINDEXED, tokenize='unicode61 remove_diacritics 2');`

func re(pattern string) *regexp2.Regexp {
	r := regexp2.MustCompile(pattern, regexp2.None)
	r.MatchTimeout = 2 * time.Second
	return r
}

var code = re("```[\\s\\S]*?```")
var embedded = re(`(?i)<(?:system|developer|instructions|context)[^>]*>[\s\S]*?</[^>]+>`)
var credentialURL = re(`(?i)(?:https?://)[^/\s:@]+:[^@\s]+@[^\s]+`)

type substitution struct {
	kind    string
	pattern *regexp2.Regexp
}

var substitutions = []substitution{
	{"private_key", re(`-----BEGIN [^-\n]*(?:PRIVATE|OPENSSH) KEY-----[\s\S]*?-----END [^-\n]*KEY-----`)},
	{"known_token", re(`(?i)\b(?:sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9_-]{15,}|github_pat_[A-Za-z0-9_-]{15,})\b`)},
	{"credential", re(`(?i)\b(?:password|secret|api[_-]?key|access[_-]?token|auth[_-]?token|bearer|authorization|credential)\s*(?:[:=]|\s)\s*["']?[^\s"';,]{6,}`)},
	{"credential", re(attributionprivacy.RussianPassword)},
	{"email", re(`(?<!\w)[\w.+-]+@[\w.-]+\.[A-Za-z]{2,}`)},
	{"path", re(`(?<!\w)/(?:Users|home|private|var|opt|root)/[^\s,;:]+`)},
	{"mention", re(`(?<!\w)@[\w.-]{2,}`)},
	{"author", re(`\bby\s+[\w.-]+`)},
}
var issuePattern = re(`(?i)https://github\.com/[\w.-]+/[\w.-]+/(?:issues|pull)/[1-9]\d*`)
var repoURL = re(`(?i)^(?:https?|ssh)://(?:[^@/]+@)?(?:github\.com|[\w.-]+)/(?:([^/\s]+)/([^/\s]+?))(?:\.git)?/?$`)
var repoPair = re(`^[\w.-]+/[\w.-]+$`)

func replace(r *regexp2.Regexp, s, with string) (string, int, error) {
	n := 0
	out, e := r.ReplaceFunc(s, func(regexp2.Match) string { n++; return with }, 0, -1)
	return out, n, e
}
func trim(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
func sanitized(text string, limit int, counts, redactions map[string]int) (string, error) {
	var err error
	text, _, err = replace(code, text, " [code omitted] ")
	if err != nil {
		return "", err
	}
	text, _, err = replace(embedded, text, " [embedded block omitted] ")
	if err != nil {
		return "", err
	}
	text, _, err = replace(credentialURL, text, "[credential URL omitted]")
	if err != nil {
		return "", err
	}
	for _, s := range substitutions {
		var n int
		text, n, err = replace(s.pattern, text, "["+s.kind+" omitted]")
		if err != nil {
			return "", err
		}
		redactions[s.kind] += n
	}
	text = strings.Join(strings.Fields(text), " ")
	for _, prefix := range []string{"[CONTEXT COMPACTION", "[ASYNC DELEGATION", "[OUT-OF-BAND USER", "[STILL IN PROGRESS"} {
		if strings.HasPrefix(text, prefix) {
			counts["excluded_synthetic_preface"]++
			return "", nil
		}
	}
	if limit <= 0 {
		return text, nil
	}
	return trim(text, limit), nil
}
func refs(text string) (string, error) {
	found := map[string]bool{}
	for m, e := issuePattern.FindStringMatch(text); e == nil && m != nil; m, e = issuePattern.FindNextMatch(m) {
		found[m.String()] = true
	}
	list := make([]string, 0, len(found))
	for s := range found {
		list = append(list, s)
	}
	sort.Strings(list)
	if len(list) > 8 {
		list = list[:8]
	}
	quoted := make([]string, len(list))
	for i, s := range list {
		v, _ := json.Marshal(s)
		quoted[i] = string(v)
	}
	return "[" + strings.Join(quoted, ", ") + "]", nil
}
func repository(v any) any {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	s = strings.TrimSpace(s)
	if strings.Contains(s, "://") {
		m, e := repoURL.FindStringMatch(s)
		if e != nil || m == nil {
			return nil
		}
		return strings.ToLower(m.GroupByNumber(1).String() + "/" + m.GroupByNumber(2).String())
	}
	if strings.HasPrefix(s, "/") {
		v := strings.ToLower(filepath.Base(s))
		if v == "." || v == "/" || v == "" {
			return nil
		}
		return v
	}
	if m, e := repoPair.FindStringMatch(s); e == nil && m != nil {
		return strings.ToLower(s)
	}
	return nil
}
func gitBranch(v any, counts, redactions map[string]int) (any, error) {
	s, ok := v.(string)
	if !ok || utf8.RuneCountInString(s) >= 250 {
		return nil, nil
	}
	return sanitized(s, 100, counts, redactions)
}
func first(a, b any) any {
	if a == nil || a == "" {
		return b
	}
	return a
}
func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func pyString(v any) string {
	if v == nil {
		return "None"
	}
	if f, ok := v.(float64); ok {
		s := strconv.FormatFloat(f, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
		return s
	}
	return fmt.Sprint(v)
}
func stampBefore(v any, cutoff time.Time) string {
	var t time.Time
	var err error
	switch x := v.(type) {
	case int64:
		t = time.Unix(x, 0).UTC()
	case float64:
		sec := int64(x)
		// datetime.fromtimestamp rounds to microseconds before isoformat
		// truncates to milliseconds. Floating-point nanoseconds lose parity
		// near millisecond boundaries.
		t = time.Unix(sec, int64(math.Round((x-float64(sec))*1e6))*1000).UTC()
	case string:
		s := strings.ReplaceAll(x, "Z", "+00:00")
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02T15:04:05.999999999-07:00", "2006-01-02 15:04:05-07:00", "2006-01-02T15:04:05-07:00"} {
			t, err = time.Parse(layout, s)
			if err == nil {
				break
			}
		}
		if err != nil {
			return ""
		}
	default:
		return ""
	}
	if !t.Before(cutoff) {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func eventID(key []byte, agent, source, locator string) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(strings.Join([]string{"event", agent, source, locator}, "\x00")))
	return strings.ToUpper(agent[:1]) + hex.EncodeToString(h.Sum(nil))[:24]
}
func sourceID(key []byte, agent, native string) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(strings.Join([]string{"source", agent, native}, "\x00")))
	return strings.ToUpper(agent[:1]) + hex.EncodeToString(h.Sum(nil))[:24]
}
func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type builder struct {
	tx                *sql.Tx
	key               []byte
	result            Result
	cutoff            time.Time
	cohortStart       time.Time
	extractedSources  []ExtractedSource
	extractedSegments []ExtractedSegment
}

func (b *builder) source(sid, agent, started, ended string, title, repository, branch, lineage, parent any, fingerprint string) error {
	var name string
	var e error
	if t, ok := title.(string); ok {
		name, e = sanitized(t, 180, b.result.Counts, b.result.Redactions)
		if e != nil {
			return e
		}
	}
	missing := 0
	if name == "" {
		missing = 1
	}
	if b.tx == nil {
		asText := func(v any) string { s, _ := v.(string); return s }
		b.extractedSources = append(b.extractedSources, ExtractedSource{ID: sid, Agent: agent, Started: started, Ended: ended, Title: name, Lineage: asText(lineage), Parent: asText(parent), Repository: asText(repository), Branch: asText(branch), Fingerprint: fingerprint})
		b.result.Counts["sources_"+agent]++
		b.result.Counts["missing_titles_"+agent] += missing
		return nil
	}
	if _, e = b.tx.Exec(`INSERT INTO sources VALUES(?,?,?,?,?,?,?,?,?,?,?)`, sid, agent, null(started), null(ended), null(name), missing, repository, branch, lineage, parent, fingerprint); e != nil {
		return e
	}
	if name != "" {
		if _, e = b.tx.Exec(`INSERT INTO fulltext(title,request,source_id,segment_id) VALUES(?,?,?,?)`, name, "", sid, ""); e != nil {
			return e
		}
	}
	b.result.Counts["sources_"+agent]++
	b.result.Counts["missing_titles_"+agent] += missing
	return nil
}
func (b *builder) request(sid, agent, locator, stamp, origin string, text any, uid string, seen map[string]bool) error {
	return b.requestAt(sid, agent, locator, stamp, origin, text, uid, seen, -1)
}
func (b *builder) requestAt(sid, agent, locator, stamp, origin string, text any, uid string, seen map[string]bool, offset int64) error {
	if !b.cohortStart.IsZero() && stamp != "" && stamp < b.cohortStart.Format("2006-01-02T15:04:05.000Z") {
		return nil
	}
	raw, ok := text.(string)
	if !ok {
		return nil
	}
	excerpt, e := sanitized(Instruction(raw), 0, b.result.Counts, b.result.Redactions)
	if e != nil {
		return e
	}
	if excerpt == "" || stamp == "" {
		return nil
	}
	inherited := 0
	if uid != "" && seen != nil {
		if seen[uid] {
			inherited = 1
		}
		seen[uid] = true
	}
	seg := eventID(b.key, agent, sid, locator)
	references, e := refs(excerpt)
	if e != nil {
		return e
	}
	if b.tx == nil {
		b.extractedSegments = append(b.extractedSegments, ExtractedSegment{ID: seg, SourceID: sid, Agent: agent, Locator: locator, UID: uid, Offset: offset, Timestamp: stamp, Origin: origin, Request: excerpt, NativeText: raw, Inherited: inherited != 0})
		b.result.Counts["requests_"+agent]++
		b.result.Counts["inherited_"+agent] += inherited
		return nil
	}
	if _, e = b.tx.Exec(`INSERT INTO segments VALUES(?,?,?,?,?,?,?)`, seg, sid, stamp, origin, excerpt, references, inherited); e != nil {
		return e
	}
	if _, e = b.tx.Exec(`INSERT INTO fulltext(title,request,source_id,segment_id) VALUES(?,?,?,?)`, "", excerpt, sid, seg); e != nil {
		return e
	}
	b.result.Counts["requests_"+agent]++
	b.result.Counts["inherited_"+agent] += inherited
	return nil
}

type request struct {
	locator, stamp, origin string
	offset                 int64
	text                   any
}

func (b *builder) jsonl(ctx context.Context, sid string, entry Entry) error {
	var firstStamp, last, title, native string
	var repositoryValue, branchValue any
	requests := []request{}
	var invocation codexInvocation
	var e error
	consume := func(line int, offset int64, raw []byte) error {
		var d map[string]any
		if json.Unmarshal([]byte(strings.ToValidUTF8(string(raw), "�")), &d) != nil || d == nil {
			b.result.Counts["bad_jsonl_rows"]++
			return nil
		}
		if entry.Prefix != nil {
			var id string
			if entry.Agent == "claude" {
				id, _ = d["sessionId"].(string)
			} else if d["type"] == "session_meta" {
				id, _ = obj(d["payload"])["id"].(string)
			}
			if id != "" {
				if len(id) > 256 || strings.ContainsRune(id, 0) || native != "" && native != id {
					return errors.New("mixed native JSONL sessions")
				}
				native = id
			}
		}
		s := stampBefore(d["timestamp"], b.cutoff)
		if s == "" {
			return nil
		}
		if firstStamp == "" {
			firstStamp = s
		}
		last = s
		if entry.Agent == "codex" {
			p := obj(d["payload"])
			if d["type"] == "session_meta" && p != nil {
				invocation.observe(p)
				g := obj(p["git"])
				repositoryValue = first(repository(g["repository_url"]), repository(p["cwd"]))
				branchValue, e = gitBranch(g["branch"], b.result.Counts, b.result.Redactions)
				if e != nil {
					return e
				}
			}
			if d["type"] == "response_item" && p["type"] == "message" && p["role"] == "user" {
				parts := []string{}
				content, _ := p["content"].([]any)
				for _, v := range content {
					item := obj(v)
					if item["type"] == "input_text" {
						if s, ok := item["text"].(string); ok {
							parts = append(parts, s)
						}
					}
				}
				text := strings.Join(parts, " ")
				if text != "" {
					requests = append(requests, request{fmt.Sprintf("line:%d", line), s, "codex.response_item.user", offset, text})
				}
			}
		} else if d["type"] == "user" && d["isMeta"] != true && d["isSidechain"] != true && (d["agentId"] == nil || d["agentId"] == "") {
			// Delegated worker prompts are not direct human requests.
			repositoryValue = first(repositoryValue, first(repository(d["gitUrl"]), repository(d["cwd"])))
			if branchValue == nil {
				branchValue, e = gitBranch(d["gitBranch"], b.result.Counts, b.result.Redactions)
				if e != nil {
					return e
				}
			}
			content := obj(d["message"])["content"]
			if text := ClaudeText(content); text != "" {
				requests = append(requests, request{fmt.Sprintf("line:%d", line), s, "claude.user", offset, text})
			}
		}
		return nil
	}
	var digest string
	if entry.Prefix != nil {
		line := 0
		e = entry.Prefix.Walk(ctx, entry.Agent == "codex", func(offset int64, raw []byte) error {
			line++
			return consume(line, offset, raw)
		})
		if e != nil {
			return e
		}
		if firstStamp != "" && native == "" {
			return errors.New("native JSONL session unavailable")
		}
		digest = entry.Prefix.Digest()
	} else {
		digest, e = readLegacyJSONL(entry.SourcePath, consume)
		if e != nil {
			return e
		}
	}
	if firstStamp == "" {
		b.result.Counts["empty_pre_cutoff_"+entry.Agent]++
		return nil
	}
	if e = b.source(sid, entry.Agent, firstStamp, last, title, repositoryValue, branchValue, sid, nil, digest); e != nil {
		return e
	}
	if entry.Prefix != nil && b.tx == nil {
		b.extractedSources[len(b.extractedSources)-1].NativeSessionID = native
	}
	for _, r := range requests {
		// Native session metadata can follow the first response item. Classify
		// after reading the complete stream, before indexing any request text.
		if entry.Agent == "codex" && !b.cohortStart.IsZero() {
			text, _ := r.text.(string)
			if reason := invocation.exclusion(text, requests); reason != "" {
				b.result.Counts[reason]++
				if b.tx == nil && entry.Prefix != nil && (reason == "excluded_ide_commit_template" || reason == "excluded_ide_context") {
					// A coordinate can revoke a historical human-turn decision.
					// The generated instruction never enters the semantic corpus.
					b.extractedSegments = append(b.extractedSegments, ExtractedSegment{SourceID: sid, Agent: entry.Agent, Offset: r.offset, Timestamp: r.stamp, Excluded: true})
				}
				continue
			}
		}
		if e = b.requestAt(sid, entry.Agent, r.locator, r.stamp, r.origin, r.text, "", nil, r.offset); e != nil {
			return e
		}
	}
	return nil
}

// Retrospective requests keep their original projection and offsets.
func readLegacyJSONL(path string, consume func(int, int64, []byte) error) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	reader := bufio.NewReader(io.TeeReader(f, h))
	idx := ai.IndexedCodex(f, false)
	line := 0
	var nextOffset int64
	for {
		var raw []byte
		offset := nextOffset
		if idx != nil {
			line, offset, raw, err = idx.Next()
		} else {
			line++
			raw, err = reader.ReadBytes('\n')
			nextOffset += int64(len(raw))
		}
		if err != nil && err != io.EOF {
			return "", err
		}
		if len(raw) != 0 {
			if e := consume(line, offset, raw); e != nil {
				return "", e
			}
		}
		if err == io.EOF {
			break
		}
	}
	if idx != nil {
		return idx.Digest()
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func readOnly(path string, immutable bool) (*sql.DB, error) {
	uri := "file:" + filepath.ToSlash(path) + "?mode=ro"
	if immutable {
		uri += "&immutable=1"
	}
	db, e := sql.Open("sqlite", uri)
	if e != nil {
		return nil, e
	}
	if _, e = db.Exec("pragma query_only=on"); e != nil {
		db.Close()
		return nil, e
	}
	return db, nil
}

// A session title has no independent timestamp. If its session predates the
// cohort, it may contain pre-window user text and cannot be sent to inference.
func (b *builder) hermesTitle(start, title any) any {
	if b.cohortStart.IsZero() {
		return title
	}
	when := stampBefore(start, b.cutoff)
	if when == "" || when < b.cohortStart.UTC().Format("2006-01-02T15:04:05.000Z") {
		return nil
	}
	return title
}

func (b *builder) hermes(ctx context.Context, state *sql.DB, lookup map[string]string) error {
	parents := map[string]string{}
	rows, e := state.QueryContext(ctx, `select id,parent_session_id from sessions where started_at<?`, float64(b.cutoff.UnixMilli())/1000)
	if e != nil {
		return e
	}
	for rows.Next() {
		var id string
		var p sql.NullString
		if e = rows.Scan(&id, &p); e != nil {
			break
		}
		parents[id] = p.String
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return e
	}
	root := func(s string) string {
		seen := map[string]bool{}
		for {
			p, ok := parents[s]
			if !ok || p == "" || seen[s] {
				return s
			}
			if _, ok = parents[p]; !ok {
				return s
			}
			seen[s] = true
			s = p
		}
	}
	rows, e = state.QueryContext(ctx, `select id,started_at,ended_at,title,cwd,git_repo_root,git_branch,parent_session_id from sessions where started_at<? order by started_at,id`, float64(b.cutoff.UnixMilli())/1000)
	if e != nil {
		return e
	}
	for rows.Next() {
		var id string
		var start, end, title, cwd, gitrepo, branch, parent any
		if e = rows.Scan(&id, &start, &end, &title, &cwd, &gitrepo, &branch, &parent); e != nil {
			break
		}
		sid := lookup[id]
		if sid == "" {
			b.result.Counts["hermes_session_not_in_frozen_inventory"]++
			continue
		}
		rid := lookup[root(id)]
		if rid == "" {
			rid = sourceID(b.key, "hermes", root(id))
		}
		var pid any
		if p, ok := parent.(string); ok && p != "" {
			pid = null(lookup[p])
		}
		repositoryValue := first(repository(gitrepo), repository(cwd))
		gitbranch, be := gitBranch(branch, b.result.Counts, b.result.Redactions)
		if be != nil {
			e = be
			break
		}
		fingerprint := digest([]byte(pyString(start) + "|" + pyString(end) + "|" + pyString(title) + "|" + pyString(parent)))
		ended := ""
		if end != nil {
			ended = stampBefore(end, b.cutoff)
		}
		e = b.source(sid, "hermes", stampBefore(start, b.cutoff), ended, b.hermesTitle(start, title), repositoryValue, gitbranch, rid, pid, fingerprint)
		if e != nil {
			break
		}
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return e
	}
	seen := map[string]map[string]bool{}
	rows, e = state.QueryContext(ctx, `select m.id,m.session_id,m.timestamp,m.content,m.message_uid from messages m join sessions s on s.id=m.session_id where s.started_at<? and m.timestamp<? and m.role='user' and m.display_kind is null and coalesce(m._compressed_summary,0)=0 order by m.id`, float64(b.cutoff.UnixMilli())/1000, float64(b.cutoff.UnixMilli())/1000)
	if e != nil {
		return e
	}
	for rows.Next() {
		var mid int64
		var sid, uid string
		var t, text any
		var nuid sql.NullString
		if e = rows.Scan(&mid, &sid, &t, &text, &nuid); e != nil {
			break
		}
		source := lookup[sid]
		if source == "" {
			continue
		}
		uid = nuid.String
		rid := lookup[root(sid)]
		if rid == "" {
			rid = sourceID(b.key, "hermes", root(sid))
		}
		if seen[rid] == nil {
			seen[rid] = map[string]bool{}
		}
		e = b.request(source, "hermes", fmt.Sprintf("row:%d", mid), stampBefore(t, b.cutoff), "hermes.direct_user", text, uid, seen[rid])
		if e != nil {
			break
		}
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	return e
}

// OpenCode uses only the validated collector's native user-message projection.
// Its fingerprint includes selected part text, including committed WAL changes.
func (b *builder) opencode(ctx context.Context, sid string, entry Entry) error {
	snapshot, err := attributionopencode.ReadRange(ctx, entry.SourcePath, b.cohortStart, b.cutoff)
	if err != nil || entry.NativeSessionID == "" || !snapshot.Sessions[entry.NativeSessionID] {
		return errors.New("OpenCode native session unavailable")
	}
	started, ended := "", ""
	cutoff := b.cutoff.Format("2006-01-02T15:04:05.000Z")
	for _, user := range snapshot.Users {
		if user.SessionID != entry.NativeSessionID || user.Timestamp >= cutoff {
			continue
		}
		if started == "" || user.Timestamp < started {
			started = user.Timestamp
		}
		if user.Timestamp > ended {
			ended = user.Timestamp
		}
	}
	if started == "" {
		return nil
	}
	if first := snapshot.Started[entry.NativeSessionID]; first > 0 {
		started = time.UnixMilli(first).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	if err := b.source(sid, "opencode", started, ended, nil, nil, nil, sid, nil, snapshot.Fingerprint); err != nil {
		return err
	}
	for _, user := range snapshot.Users {
		if user.SessionID != entry.NativeSessionID || user.Timestamp >= cutoff || !b.cohortStart.IsZero() && user.Timestamp < b.cohortStart.Format("2006-01-02T15:04:05.000Z") {
			continue
		}
		locator := fmt.Sprintf("message:%s:%d", user.MessageID, user.Ordinal)
		if err := b.request(sid, "opencode", locator, user.Timestamp, "opencode.direct_user", user.Text, "", nil); err != nil {
			return err
		}
	}
	return nil
}

// Build follows the frozen Python source population and title-only projection.
// Inputs remain untouched; any partial output is removed when an error occurs.
func Build(ctx context.Context, c Config) (Result, error) {
	return build(ctx, c, false)
}

// BuildSealed reads a caller-verified, sidecar-free Hermes snapshot without
// creating SQLite WAL/SHM sidecars. It preserves Build's selection and schema.
func BuildSealed(ctx context.Context, c Config) (Result, error) {
	if c.HermesLive {
		return Result{}, errors.New("BuildSealed cannot read a live Hermes WAL database")
	}
	return build(ctx, c, true)
}

func build(ctx context.Context, c Config, immutableState bool) (Result, error) {
	result := Result{Counts: map[string]int{}, Redactions: map[string]int{}}
	cutoff, err := effectiveCutoff(c.CutoffUTC)
	if err != nil {
		return result, err
	}
	var cohortStart time.Time
	if c.HermesLive && c.CohortStartUTC == "" {
		return result, errors.New("HermesLive requires CohortStartUTC")
	}
	if c.CohortStartUTC != "" {
		cohortStart, err = effectiveCutoff(c.CohortStartUTC)
		if err != nil || !cohortStart.Before(cutoff) {
			return result, errors.New("invalid CohortStartUTC window")
		}
	}
	if c.SourceMap == "" || c.IdentityKey == "" || c.Output == "" || c.TitlesOutput == "" || c.Output == c.TitlesOutput {
		return result, errors.New("all distinct explicit inputs and outputs are required")
	}
	key, e := os.ReadFile(c.IdentityKey)
	if e != nil {
		return result, e
	}
	raw, e := os.ReadFile(c.SourceMap)
	if e != nil {
		return result, e
	}
	inventory := map[string]Entry{}
	if e = json.Unmarshal(raw, &inventory); e != nil {
		return result, e
	}
	var state *sql.DB
	needsHermes := false
	for _, entry := range inventory {
		needsHermes = needsHermes || entry.Agent == "hermes"
	}
	if needsHermes && c.HermesState == "" {
		return result, errors.New("selected Hermes state mismatch")
	}
	if needsHermes {
		state, e = readOnly(c.HermesState, immutableState)
		if e != nil {
			return result, e
		}
		defer state.Close()
	}
	// Reserve both names before any work so existing artifacts cannot be overwritten.
	file, e := os.OpenFile(c.Output, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return result, e
	}
	file.Close()
	title, e := os.OpenFile(c.TitlesOutput, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		os.Remove(c.Output)
		return result, e
	}
	title.Close()
	success := false
	defer func() {
		if !success {
			os.Remove(c.Output)
			os.Remove(c.TitlesOutput)
		}
	}()
	db, e := sql.Open("sqlite", c.Output)
	if e != nil {
		return result, e
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, e = db.ExecContext(ctx, schema); e != nil {
		return result, e
	}
	if _, e = db.ExecContext(ctx, "pragma foreign_keys=on"); e != nil {
		return result, e
	}
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return result, e
	}
	defer tx.Rollback()
	b := builder{tx: tx, key: key, result: result, cutoff: cutoff, cohortStart: cohortStart}
	if e = b.generic(c.Generic); e != nil {
		return result, e
	}
	ids := make([]string, 0, len(inventory))
	lookup := map[string]string{}
	for sid, entry := range inventory {
		ids = append(ids, sid)
		if entry.Agent == "hermes" {
			lookup[entry.NativeSessionID] = sid
		}
	}
	sort.Strings(ids)
	for _, sid := range ids {
		entry := inventory[sid]
		if entry.Agent == "hermes" {
			continue
		}
		if entry.Agent == "opencode" {
			if e = b.opencode(ctx, sid, entry); e != nil {
				return result, errors.New("OpenCode source unavailable")
			}
			continue
		}
		if entry.Agent != "codex" && entry.Agent != "claude" {
			return result, fmt.Errorf("unsupported agent %q", entry.Agent)
		}
		if e = b.jsonl(ctx, sid, entry); e != nil {
			return result, fmt.Errorf("source %s: %w", sid, e)
		}
	}
	if needsHermes {
		if c.HermesLive {
			e = b.hermesLive(ctx, state, lookup, cohortStart)
		} else {
			e = b.hermes(ctx, state, lookup)
		}
		if e != nil {
			return result, e
		}
	}
	if e = tx.Commit(); e != nil {
		return result, e
	}
	if _, e = db.ExecContext(ctx, "pragma optimize"); e != nil {
		return result, e
	}
	// A is a full metadata population with no request rows or request FTS entries.
	// Clone the FTS rowids as well: inserting just the title rows into a new
	// database would change their rowids and tie-breaking search order.
	quoted := strings.ReplaceAll(c.TitlesOutput, "'", "''")
	if _, e = db.ExecContext(ctx, "VACUUM INTO '"+quoted+"'"); e != nil {
		return result, e
	}
	titles, e := sql.Open("sqlite", c.TitlesOutput)
	if e != nil {
		return result, e
	}
	defer titles.Close()
	titles.SetMaxOpenConns(1)
	if _, e = titles.ExecContext(ctx, `DELETE FROM fulltext WHERE segment_id!=""; DELETE FROM segments; PRAGMA optimize;`); e != nil {
		return result, e
	}
	if _, e = titles.ExecContext(ctx, "vacuum"); e != nil {
		return result, e
	}
	for _, path := range []string{c.Output, c.TitlesOutput} {
		if e = os.Chmod(path, 0600); e != nil {
			return result, e
		}
	}
	success = true
	return result, nil
}
