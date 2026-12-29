//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/attribution"
)

// LocalHermesDirectText is a transient attribution projection. Native IDs are
// deliberately unavailable to JSON serializers; snippets are bounded and
// sanitized. A message timestamp is not a turn boundary or a duration.
type LocalHermesDirectText struct {
	ID               int64  `json:"-"`
	SessionID        string `json:"-"`
	MessageUID       string `json:"-"`
	Classification   string `json:"classification"`
	IndependentHuman bool   `json:"independentHuman"`
	Snippet          string `json:"-"`
}

type hermesTextSession struct{ parent, source, created, config, origin, endReason string }

// ErrHermesDirectTextBudget marks an unavailable snapshot, never a complete
// prefix. A retry must read the whole pinned source to retain provenance.
var ErrHermesDirectTextBudget = errors.New("Hermes direct text unavailable: snapshot budget exceeded")

type hermesTextBudget struct {
	sessionRows, sessionBytes, messageRows, messageBytes int
}

var defaultHermesTextBudget = hermesTextBudget{4096, 8 * 1024 * 1024, 8192, 16 * 1024 * 1024}

// ReadLocalHermesDirectText reads only the explicitly named SQLite file. It
// refuses absent provenance columns and never discovers another source. The
// result is all-or-nothing; do not persist native IDs or infer turn duration.
func ReadLocalHermesDirectText(ctx context.Context, path string, taskTerms ...string) ([]LocalHermesDirectText, error) {
	return readLocalHermesDirectText(ctx, path, nil, taskTerms...)
}

// ReadLocalHermesDirectTextCurated is limited to an explicitly attested local
// replay. The caller must bind approved IDs to the exact source hash; this
// opt-in does not establish the original message's human provenance.
func ReadLocalHermesDirectTextCurated(ctx context.Context, path string, approved map[int64]bool, taskTerms ...string) ([]LocalHermesDirectText, error) {
	return readLocalHermesDirectTextBudgetCurated(ctx, path, nil, defaultHermesTextBudget, approved, taskTerms...)
}

// afterOpen is only for deterministic replacement tests.
func readLocalHermesDirectText(ctx context.Context, path string, afterOpen func(), taskTerms ...string) (_ []LocalHermesDirectText, err error) {
	return readLocalHermesDirectTextBudget(ctx, path, afterOpen, defaultHermesTextBudget, taskTerms...)
}

func readLocalHermesDirectTextBudget(ctx context.Context, path string, afterOpen func(), budget hermesTextBudget, taskTerms ...string) (_ []LocalHermesDirectText, err error) {
	return readLocalHermesDirectTextBudgetCurated(ctx, path, afterOpen, budget, nil, taskTerms...)
}

func readLocalHermesDirectTextBudgetCurated(ctx context.Context, path string, afterOpen func(), budget hermesTextBudget, approved map[int64]bool, taskTerms ...string) (_ []LocalHermesDirectText, err error) {
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if approved != nil {
		if err = CheckHermesSourceSealed(path); err != nil {
			return nil, err
		}
	}
	fh, err := openClockoliSource(path)
	if err != nil {
		return nil, errors.New("open Hermes source failed")
	}
	defer fh.Close()
	initial, err := fh.Stat()
	if err != nil {
		return nil, errors.New("stat Hermes source failed")
	}
	if !initial.Mode().IsRegular() {
		return nil, errors.New("Hermes source is not a regular file")
	}
	identity, err := clockoliJSONLFileID(fh, initial)
	if err != nil {
		return nil, err
	}
	if identity == "" {
		return nil, errors.New("Hermes source identity unavailable")
	}
	stable := func() error {
		if e := ctx.Err(); e != nil {
			return e
		}
		held, e := fh.Stat()
		if e != nil {
			return errors.New("Hermes source changed during read")
		}
		current, e := os.Stat(path)
		if e != nil {
			return errors.New("Hermes source changed during read")
		}
		if !os.SameFile(initial, held) || !os.SameFile(initial, current) || initial.Size() != held.Size() || initial.Size() != current.Size() || !initial.ModTime().Equal(held.ModTime()) || !initial.ModTime().Equal(current.ModTime()) {
			return errors.New("Hermes source replaced during read")
		}
		return nil
	}
	if err = stable(); err != nil {
		return nil, err
	}
	// The hook simulates rotation after pinning the source and before
	// opening the SQLite reader (which may deny delete sharing).
	if afterOpen != nil {
		afterOpen()
		if err = stable(); err != nil {
			return nil, err
		}
	}
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return nil, errors.New("open Hermes database failed")
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	check := func() error {
		return conn.Raw(func(driverConn any) error { return openCodeSQLiteOpenedMainFileMatches(driverConn, identity) })
	}
	if err = check(); err != nil {
		return nil, err
	}
	if err = stable(); err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	sc, err := localHermesColumns(ctx, tx, "sessions")
	if err != nil {
		return nil, err
	}
	mc, err := localHermesColumns(ctx, tx, "messages")
	if err != nil {
		return nil, err
	}
	for _, col := range []string{"source", "created_source", "parent_session_id", "model_config", "origin_json", "end_reason"} {
		if !sc[col] {
			return nil, localHermesInvalid("missing Hermes session provenance: %s", col)
		}
	}
	for _, col := range []string{"content", "display_kind", "message_uid"} {
		if !mc[col] {
			return nil, localHermesInvalid("missing Hermes message provenance: %s", col)
		}
	}
	if err = localHermesValidateMessageIDs(ctx, tx); err != nil {
		return nil, err
	}
	if err = localHermesValidateSessionIDs(ctx, tx); err != nil {
		return nil, err
	}
	sessions := map[string]hermesTextSession{}
	sessionBytes := 0
	// Session metadata is preflighted per bounded ID page, before copying values.
	var after, bound string
	for {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		if bound == "" {
			if e := tx.QueryRowContext(ctx, "SELECT MAX(id) FROM sessions").Scan(&bound); e == sql.ErrNoRows {
				return nil, localHermesInvalid("empty session schema")
			} else if e != nil {
				return nil, e
			}
		}
		q := "SELECT id,source,created_source,parent_session_id,model_config,origin_json,end_reason FROM sessions WHERE id > ? AND id <= ? ORDER BY id LIMIT ?"
		if err = localHermesPreflightBytes(ctx, tx, q, after, bound, localHermesMaxPageSize, 0, []string{"id", "source", "created_source", "parent_session_id", "model_config", "origin_json", "end_reason"}, nil); err != nil {
			return nil, err
		}
		rows, e := tx.QueryContext(ctx, q, after, bound, localHermesMaxPageSize)
		if e != nil {
			return nil, e
		}
		n := 0
		for rows.Next() {
			var id string
			var source, created, parent, config, origin, endReason sql.NullString
			if e = rows.Scan(&id, &source, &created, &parent, &config, &origin, &endReason); e != nil {
				break
			}
			if !openCodeMetadataID(id) || len(source.String) > localHermesMaxFieldBytes || len(created.String) > localHermesMaxFieldBytes || len(parent.String) > localHermesMaxFieldBytes || len(config.String) > localHermesMaxFieldBytes || len(origin.String) > localHermesMaxFieldBytes || len(endReason.String) > localHermesMaxFieldBytes {
				e = localHermesInvalid("invalid Hermes session provenance")
				break
			}
			sessionBytes += len(id) + len(source.String) + len(created.String) + len(parent.String) + len(config.String) + len(origin.String) + len(endReason.String)
			if len(sessions) >= budget.sessionRows || sessionBytes > budget.sessionBytes {
				e = ErrHermesDirectTextBudget
				break
			}
			sessions[id] = hermesTextSession{parent.String, source.String, created.String, config.String, origin.String, endReason.String}
			after = id
			n++
		}
		if e == nil {
			e = rows.Err()
		}
		_ = rows.Close()
		if e != nil {
			return nil, e
		}
		if n < localHermesMaxPageSize || after == bound {
			break
		}
	}
	// Keep raw content only for the current SQL row. Provenance is resolved
	// within the pinned transaction; only sanitized projections survive.
	seenUID := map[string]bool{}
	result := make([]LocalHermesDirectText, 0)
	messageBytes := 0
	type item struct {
		row                 LocalHermesDirectText
		role, content, kind string
		compressed          bool
	}
	var idAfter, idBound int64
	if err = tx.QueryRowContext(ctx, "SELECT coalesce(MAX(id),0) FROM messages").Scan(&idBound); err != nil {
		return nil, err
	}
	for idAfter < idBound {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		q := "SELECT session_id,role,content,display_kind,message_uid FROM messages WHERE id > ? AND id <= ? ORDER BY id LIMIT ?"
		if err = localHermesPreflightBytes(ctx, tx, q, idAfter, idBound, localHermesMaxPageSize, 0, []string{"session_id", "role", "content", "display_kind", "message_uid"}, nil); err != nil {
			return nil, err
		}
		var oversized int
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM
			(SELECT content FROM messages WHERE id > ? AND id <= ? ORDER BY id LIMIT ?)
			WHERE octet_length(content) > ?)`, idAfter, idBound, localHermesMaxPageSize, localHermesMaxFieldBytes).Scan(&oversized); err != nil {
			return nil, err
		}
		if oversized != 0 {
			return nil, localHermesInvalid("Hermes message content byte limit exceeded")
		}
		compression := "0"
		if mc["_compressed_summary"] {
			compression = "_compressed_summary"
		}
		rows, e := tx.QueryContext(ctx, "SELECT id,session_id,role,content,display_kind,message_uid,"+compression+" FROM messages WHERE id > ? AND id <= ? ORDER BY id LIMIT ?", idAfter, idBound, localHermesMaxPageSize)
		if e != nil {
			return nil, e
		}
		n := 0
		for rows.Next() {
			var m item
			var content, kind, uid sql.NullString
			var compressed sql.NullInt64
			if e = rows.Scan(&m.row.ID, &m.row.SessionID, &m.role, &content, &kind, &uid, &compressed); e != nil {
				break
			}
			if !openCodeMetadataID(m.row.SessionID) || len(m.role) > localHermesMaxFieldBytes || len(content.String) > localHermesMaxFieldBytes || len(kind.String) > localHermesMaxFieldBytes || len(uid.String) > localHermesMaxFieldBytes || !utf8.ValidString(content.String) || !compressed.Valid || compressed.Int64 < 0 || compressed.Int64 > 1 {
				e = localHermesInvalid("invalid Hermes message provenance or content")
				break
			}
			messageBytes += len(m.row.SessionID) + len(m.role) + len(content.String) + len(kind.String) + len(uid.String)
			if len(result) >= budget.messageRows || messageBytes > budget.messageBytes {
				e = ErrHermesDirectTextBudget
				break
			}
			m.content = content.String
			m.kind = kind.String
			m.row.MessageUID = uid.String
			m.compressed = compressed.Int64 == 1
			result = append(result, classifyHermesText(m.row, m.role, m.content, m.kind, m.compressed, sessions, seenUID, approved != nil, approved[m.row.ID], taskTerms))
			idAfter = m.row.ID
			n++
		}
		if e == nil {
			e = rows.Err()
		}
		_ = rows.Close()
		if e != nil {
			return nil, e
		}
		if n < localHermesMaxPageSize {
			break
		}
	}
	if err = stable(); err != nil {
		return nil, err
	}
	if err = check(); err != nil {
		return nil, err
	}
	if approved != nil {
		if err = CheckHermesSourceSealed(path); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// classifyHermesText holds no transcript after one row is processed.
func classifyHermesText(row LocalHermesDirectText, role, content, kind string, compressed bool, sessions map[string]hermesTextSession, seenUID map[string]bool, curatedMode, curated bool, taskTerms []string) LocalHermesDirectText {
	// A parent pointer alone can mean delegation; only roots are promoted.
	lineageRoot := func(id string) string {
		visited := map[string]bool{}
		for {
			if visited[id] {
				return ""
			}
			visited[id] = true
			s, ok := sessions[id]
			if !ok {
				return ""
			}
			if s.parent == "" {
				return id
			}
			id = s.parent
		}
	}
	s, ok := sessions[row.SessionID]
	root := lineageRoot(row.SessionID)
	uidKey := root + "\x00" + row.MessageUID
	// Only a complete local TUI chain of compression-ended parents is a
	// continuation. A parent pointer without that edge can also be delegation.
	curatedLineage := curatedHermesRootMetadata(s, kind) && root != ""
	if curatedLineage && s.parent != "" {
		// Without a stable UID an inherited child row cannot be distinguished
		// from a fresh instruction by this metadata-only projection.
		if row.MessageUID == "" {
			curatedLineage = false
		}
		for id := row.SessionID; curatedLineage && id != root; {
			child := sessions[id]
			parent := sessions[child.parent]
			if child.source != "local" || child.created != "tui" || !curatedHermesRootMetadata(parent, "") || parent.endReason != "compression" {
				curatedLineage = false
				break
			}
			id = child.parent
		}
	}
	// Even an unapproved ancestor can carry an inherited UID in an approved
	// continuation. Record its UID without publishing its text.
	if curatedMode && row.MessageUID != "" && root != "" && role == "user" && !compressed && kind == "" && !syntheticHermesUser(content) && s.parent == "" && curatedLineage {
		defer func() { seenUID[uidKey] = true }()
	}
	switch {
	case role != "user":
		row.Classification = "non_user"
	case !ok:
		row.Classification = "unresolved"
	case compressed || syntheticHermesUser(content) || (kind == "steer" && validHermesSteer(content) && syntheticHermesUser(hermesSteerBody(content))):
		row.Classification = "compression"
	case kind == "async_delegation_notification" || kind == "notification":
		row.Classification = "notification"
	case kind == "relay":
		row.Classification = "relay"
	case row.MessageUID != "" && root != "" && seenUID[uidKey] && s.parent != "":
		row.Classification = "copy"
	case s.parent != "" && !(curated && curatedLineage):
		if _, found := sessions[s.parent]; !found {
			row.Classification = "missing_parent"
		} else {
			row.Classification = "unresolved_parent"
		}
	case curated && curatedLineage && row.MessageUID != "" && seenUID[uidKey]:
		row.Classification = "copy"
	case curated && curatedLineage:
		row.Classification = "curated_direct"
		row.IndependentHuman = true
		row.Snippet = hermesTaskSnippet(content, taskTerms)
		if row.MessageUID != "" {
			seenUID[uidKey] = true
		}
	case !((s.source == "cli" && s.created == "cli") || (s.source == "local" && s.created == "cli")) || s.config != "" || s.origin != "" || kind != "steer" || !validHermesSteer(content):
		row.Classification = "unresolved"
	case row.MessageUID != "" && seenUID[uidKey]:
		row.Classification = "copy"
	default:
		row.Classification = "direct"
		row.IndependentHuman = true
		row.Snippet = hermesTaskSnippet(hermesSteerBody(content), taskTerms)
		if row.MessageUID != "" {
			seenUID[uidKey] = true
		}
	}
	return row
}

// A hash-bound, opt-in attestation may promote an ordinary native root user
// row from the CLI/TUI, not a delegated or platform-relayed session. This
// metadata check is not proof of the original human author of the message.
func curatedHermesRootMetadata(s hermesTextSession, kind string) bool {
	if kind != "" || s.origin != "" || !((s.source == "cli" || s.source == "tui") && (s.created == "" || s.created == "cli") || s.source == "local" && s.created == "tui") {
		return false
	}
	if s.config == "" {
		return true
	}
	if strings.Contains(strings.ToLower(s.config), "delegat") || strings.Contains(strings.ToLower(s.config), "parent_session") || strings.Contains(strings.ToLower(s.config), "_branched_from") || strings.Contains(strings.ToLower(s.config), "_reset_from") {
		return false
	}
	var config map[string]json.RawMessage
	if json.Unmarshal([]byte(s.config), &config) != nil || config == nil {
		return false
	}
	for key := range config {
		if strings.Contains(strings.ToLower(key), "delegat") || strings.Contains(strings.ToLower(key), "parent") || strings.Contains(strings.ToLower(key), "branch") || strings.Contains(strings.ToLower(key), "reset") {
			return false
		}
	}
	return true
}

const hermesSteerPrefix = "[OUT-OF-BAND USER MESSAGE — a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]\n"
const hermesSteerSuffix = "\n[/OUT-OF-BAND USER MESSAGE]"

func validHermesSteer(s string) bool {
	return strings.HasPrefix(s, hermesSteerPrefix) && strings.HasSuffix(s, hermesSteerSuffix) && len(s) > len(hermesSteerPrefix)+len(hermesSteerSuffix)
}

func hermesSteerBody(s string) string {
	return strings.TrimSuffix(strings.TrimPrefix(s, hermesSteerPrefix), hermesSteerSuffix)
}

// hermesTaskSnippet exposes no text unless an explicit task term matches.
// The selected window is sanitized before it crosses the SQLite read boundary.
func hermesTaskSnippet(text string, terms []string) string {
	lower := []rune(strings.ToLower(text))
	for _, term := range terms {
		needle := []rune(strings.ToLower(strings.TrimSpace(term)))
		if len(needle) < 3 || len(needle) > 80 {
			continue
		}
		for i := 0; i+len(needle) <= len(lower); i++ {
			if string(lower[i:i+len(needle)]) != string(needle) {
				continue
			}
			original := []rune(text)
			start, end := i-80, i+len(needle)+100
			if start < 0 {
				start = 0
			}
			if end > len(original) {
				end = len(original)
			}
			return attribution.SanitizeDirectUser(string(original[start:end]), 240)
		}
	}
	return ""
}
