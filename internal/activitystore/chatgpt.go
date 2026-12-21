//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"io"
	"sort"

	"github.com/Clockoli/cli/internal/chatexport/model"
)

type ChatGPTImportResult struct {
	Added       int `json:"added"`
	Updated     int `json:"updated"`
	Repeated    int `json:"repeated"`
	Skipped     int `json:"skipped"`
	Unsupported int `json:"unsupported"`
	UnknownTime int `json:"unknown_time"`
	Branches    int `json:"branches"`
}
type ChatGPTStoredMessage struct {
	Evidence, Conversation, Role, Text, Title string
	TimestampMS, Ordinal                      int64
	TimeKnown, Selected                       bool
}

func (s *Store) chatGPTSeal(value string) ([]byte, error) {
	key := sha256.Sum256(append([]byte("clockoli-chatgpt-content-v1"), s.key[:]...))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, []byte(value), nil), nil
}
func (s *Store) chatGPTOpen(raw []byte) (string, error) {
	key := sha256.Sum256(append([]byte("clockoli-chatgpt-content-v1"), s.key[:]...))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < g.NonceSize() {
		return "", errors.New("invalid encrypted ChatGPT content")
	}
	plain, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
	return string(plain), err
}

type chatGPTPrior struct {
	digest   string
	ordinal  int64
	selected bool
	time     int64
	known    bool
}

// ImportChatGPTConversation stores one native conversation. The source cursor is
// a stable identity, not the export file revision: append and title edits never
// invalidate unrelated observations. Reimport after an interrupted write heals
// the private content projection from the same native IDs.
func (s *Store) ImportChatGPTConversation(ctx context.Context, account string, c model.Conversation, dry bool) (ChatGPTImportResult, error) {
	return s.ImportChatConversation(ctx, "chatgpt", account, c, dry)
}

type chatExportIdentity struct {
	account, conversation, source, session string
}

func validChatExportFormat(format string) bool {
	if len(format) == 0 || len(format) > 32 {
		return false
	}
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c < 'a' || c > 'z' {
			if c < '0' || c > '9' {
				if c != '-' {
					return false
				}
			}
		}
	}
	return true
}

func (s *Store) chatExportIDs(format, account, nativeConversation string) chatExportIdentity {
	if format == "chatgpt" {
		a := s.ScopedID("chatgpt-account-v1", account)
		c := s.ScopedID("chatgpt-conversation-v1", a, nativeConversation)
		return chatExportIdentity{a, c, s.ScopedID("source", "chatgpt", "json", c), s.ScopedID("session", "chatgpt", c)}
	}
	a := s.ScopedID("chat-export-account-v1", format, account)
	c := s.ScopedID("chat-export-conversation-v1", a, nativeConversation)
	return chatExportIdentity{a, c, s.ScopedID("source", "chatexport", format, c), s.ScopedID("session", "chatexport", c)}
}

func (s *Store) chatExportMessageID(format, conversation string, m model.Message) string {
	if format == "chatgpt" {
		return s.ScopedID("chatgpt-observation-v1", conversation, m.NodeID, m.MessageID)
	}
	return s.ScopedID("chat-export-observation-v1", format, conversation, m.NodeID, m.MessageID)
}

// ChatExportEvidence projects a native chat message into the same stable
// identifiers used by import. It supports a read-only import preview.
func (s *Store) ChatExportEvidence(format, account, nativeConversation string, m model.Message) (string, string) {
	conversation := s.chatExportIDs(format, account, nativeConversation).conversation
	return conversation, s.chatExportMessageID(format, conversation, m)
}

// ImportChatConversation uses the same ActivityStore and reconciliation path
// for every exported chat. ChatGPT keeps its original scoped identities.
func (s *Store) ImportChatConversation(ctx context.Context, format, account string, c model.Conversation, dry bool) (ChatGPTImportResult, error) {
	var result ChatGPTImportResult
	if account == "" || c.ID == "" || !validChatExportFormat(format) {
		return result, errors.New("missing or invalid chat export identity")
	}
	ids := s.chatExportIDs(format, account, c.ID)
	accountID, conversation, source, session := ids.account, ids.conversation, ids.source, ids.session
	sourceType := "snapshot"
	sourceHarness := "chatexport"
	if format == "chatgpt" {
		sourceType = "json"
		sourceHarness = "chatgpt"
	}
	prior := map[string]chatGPTPrior{}
	titleChanged := false
	var oldTitle []byte
	titleErr := s.db.QueryRowContext(ctx, `SELECT title FROM chat_conversations WHERE id=?`, conversation).Scan(&oldTitle)
	if titleErr == nil {
		priorTitle, e := s.chatGPTOpen(oldTitle)
		if e != nil {
			return result, e
		}
		titleChanged = priorTitle != c.Title
	} else if !errors.Is(titleErr, sql.ErrNoRows) {
		return result, titleErr
	}
	rows, err := s.db.QueryContext(ctx, `SELECT evidence_id,text_digest,ordinal,selected,timestamp_ms,time_known FROM chat_messages WHERE conversation_id=?`, conversation)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var id string
		var p chatGPTPrior
		var selected, known int
		if err = rows.Scan(&id, &p.digest, &p.ordinal, &selected, &p.time, &known); err != nil {
			break
		}
		p.selected = selected != 0
		p.known = known != 0
		prior[id] = p
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return result, err
	}
	result.Branches = c.Branches
	if c.Skipped != "" {
		result.Skipped++
		if dry {
			return result, nil
		}
		cursor, exists, e := s.Cursor(ctx, source)
		if e != nil {
			return result, e
		}
		if !exists {
			b := Batch{Source: Source{ID: source, Harness: sourceHarness, Type: sourceType, CursorState: CursorState{Generation: 1, Fingerprint: s.ScopedID("chatgpt-source-v1", source), Status: "complete"}}, Sessions: []Session{{ID: session, Status: "unknown"}}, Outcome: ScanOutcome{Status: "complete"}}
			if e = s.Apply(ctx, b); e != nil {
				return result, e
			}
		} else {
			_ = cursor
		}
		sealed, e := s.chatGPTSeal(c.Title)
		if e != nil {
			return result, e
		}
		_, e = s.db.ExecContext(ctx, `INSERT INTO chat_conversations(id,account_id,source_id,title,current_node,branches,skipped,format) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET skipped=excluded.skipped`, conversation, accountID, source, sealed, "", c.Branches, c.Skipped, format)
		if e != nil {
			return result, e
		}
		return result, nil
	}
	selected := map[string]bool{}
	var observations []Observation
	var changed []string
	cutoff := int64(1 << 62)
	if titleChanged {
		cutoff = 0
	}
	for _, m := range c.Messages {
		id := s.chatExportMessageID(format, conversation, m)
		digest := s.ScopedID("chatgpt-text-v1", m.Role, m.Text)
		old, exists := prior[id]
		selected[id] = m.Selected
		result.Unsupported += m.Unsupported
		if m.Role == "user" && !m.TimeKnown {
			result.UnknownTime++
		}
		if !exists {
			result.Added++
		} else if old.digest != digest || old.selected != m.Selected || old.ordinal != m.Ordinal || old.time != m.TimestampMS || old.known != m.TimeKnown {
			result.Updated++
		} else {
			result.Repeated++
		}
		if exists && (old.digest != digest || old.selected != m.Selected || old.ordinal != m.Ordinal || old.time != m.TimestampMS || old.known != m.TimeKnown) {
			changed = append(changed, id)
			if old.ordinal >= 0 && old.ordinal < cutoff {
				cutoff = old.ordinal
			}
			if m.Ordinal >= 0 && m.Ordinal < cutoff {
				cutoff = m.Ordinal
			}
		}
		if !exists || old.time != m.TimestampMS || old.known != m.TimeKnown {
			role := m.Role
			if role != "user" && role != "assistant" {
				role = "tool"
			}
			observations = append(observations, Observation{ID: id, SessionID: session, Kind: "message", Role: role, TimestampMS: m.TimestampMS})
		}
	}
	for id, p := range prior {
		if p.selected && !selected[id] {
			result.Updated++
			changed = append(changed, id)
			if p.ordinal < cutoff {
				cutoff = p.ordinal
			}
		}
	}
	if dry {
		return result, nil
	}
	cursor, exists, err := s.Cursor(ctx, source)
	if err != nil {
		return result, err
	}
	stable := CursorState{Generation: 1, Fingerprint: s.ScopedID("chatgpt-source-v1", source), Status: "complete"}
	if !exists || len(observations) > 0 {
		b := Batch{Source: Source{ID: source, Harness: sourceHarness, Type: sourceType, CursorState: stable}, Sessions: []Session{{ID: session, Status: "unknown"}}, Observations: observations, Outcome: ScanOutcome{Status: "complete"}}
		if exists {
			b.Expected = &cursor
		}
		if err = s.Apply(ctx, b); err != nil {
			return result, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	title, err := s.chatGPTSeal(c.Title)
	if err != nil {
		return result, err
	}
	current := s.ScopedID("chatgpt-node-v1", conversation, c.CurrentNode)
	if _, err = tx.ExecContext(ctx, `INSERT INTO chat_conversations(id,account_id,source_id,title,current_node,branches,skipped,format) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET title=excluded.title,current_node=excluded.current_node,branches=excluded.branches,skipped=excluded.skipped`, conversation, accountID, source, title, current, c.Branches, "", format); err != nil {
		return result, err
	}
	for _, m := range c.Messages {
		id := s.chatExportMessageID(format, conversation, m)
		sealed, e := s.chatGPTSeal(m.Text)
		if e != nil {
			return result, e
		}
		digest := s.ScopedID("chatgpt-text-v1", m.Role, m.Text)
		selectedInt, knownInt := 0, 0
		if m.Selected {
			selectedInt = 1
		}
		if m.TimeKnown {
			knownInt = 1
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO chat_messages(evidence_id,conversation_id,node_id,message_id,role,timestamp_ms,time_known,ordinal,selected,text,text_digest,unsupported) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(evidence_id) DO UPDATE SET role=excluded.role,timestamp_ms=excluded.timestamp_ms,time_known=excluded.time_known,ordinal=excluded.ordinal,selected=excluded.selected,text=excluded.text,text_digest=excluded.text_digest,unsupported=excluded.unsupported`, id, conversation, s.ScopedID("chatgpt-node-v1", conversation, m.NodeID), s.ScopedID("chatgpt-message-v1", conversation, m.MessageID), m.Role, m.TimestampMS, knownInt, m.Ordinal, selectedInt, sealed, digest, m.Unsupported); err != nil {
			return result, err
		}
	}
	// Explicitly deselect nodes omitted by a changed chosen branch.
	for id, p := range prior {
		if p.selected && !selected[id] {
			if _, err = tx.ExecContext(ctx, `UPDATE chat_messages SET selected=0 WHERE evidence_id=?`, id); err != nil {
				return result, err
			}
		}
	}
	if cutoff != int64(1<<62) {
		rows, e := tx.QueryContext(ctx, `SELECT evidence_id FROM chat_messages WHERE conversation_id=? AND (ordinal>=? OR selected=0)`, conversation, cutoff)
		if e != nil {
			return result, e
		}
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				break
			}
			changed = append(changed, id)
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return result, e
		}
	}
	sort.Strings(changed)
	for i, id := range changed {
		if i > 0 && id == changed[i-1] {
			continue
		}
		var protected int
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM manual_decisions WHERE obs_id=?1) OR EXISTS(SELECT 1 FROM reconciliation_decisions d JOIN attribution_overrides a ON a.context_id=d.context_id AND a.candidate_id=d.candidate_id WHERE d.evidence_id=?1)`, id).Scan(&protected); err != nil {
			return result, err
		}
		if protected != 0 {
			continue
		}
		// Manual decisions and overrides are never deleted. Automatic links
		// based on obsolete text or branch context must cease being current.
		if _, err = tx.ExecContext(ctx, `DELETE FROM reconciliation_decisions WHERE evidence_id=? AND NOT EXISTS(SELECT 1 FROM manual_decisions WHERE obs_id=?)`, id, id); err != nil {
			return result, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE reconciliation_publications SET retired=1,row_count=0,version=version+1 WHERE evidence_id=? AND retired=0`, id); err != nil {
			return result, err
		}
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}

func (s *Store) ChatGPTMessages(ctx context.Context, account string) ([]ChatGPTStoredMessage, error) {
	return s.ChatMessages(ctx, "chatgpt", account)
}

func (s *Store) ChatMessages(ctx context.Context, format, account string) ([]ChatGPTStoredMessage, error) {
	accountID := s.chatExportIDs(format, account, "_").account
	rows, err := s.db.QueryContext(ctx, `SELECT m.evidence_id,m.conversation_id,m.role,m.text,c.title,m.timestamp_ms,m.time_known,m.ordinal,m.selected FROM chat_messages m JOIN chat_conversations c ON c.id=m.conversation_id WHERE c.account_id=? ORDER BY m.conversation_id,m.ordinal,m.evidence_id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatGPTStoredMessage
	for rows.Next() {
		var m ChatGPTStoredMessage
		var body, title []byte
		var known, selected int
		if err = rows.Scan(&m.Evidence, &m.Conversation, &m.Role, &body, &title, &m.TimestampMS, &known, &m.Ordinal, &selected); err != nil {
			return nil, err
		}
		m.Text, err = s.chatGPTOpen(body)
		if err != nil {
			return nil, err
		}
		m.Title, err = s.chatGPTOpen(title)
		if err != nil {
			return nil, err
		}
		m.TimeKnown = known != 0
		m.Selected = selected != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

// ChatGPTMessagesWindow decrypts only selected, timestamped user instructions
// inside the requested evaluation and preceding-context window. Unknown-time
// instructions remain local and are counted separately, never dated by guess.
func (s *Store) ChatGPTMessagesWindow(ctx context.Context, account string, lower, upper int64) ([]ChatGPTStoredMessage, int, error) {
	return s.ChatMessagesWindow(ctx, "chatgpt", account, lower, upper)
}

func (s *Store) ChatMessagesWindow(ctx context.Context, format, account string, lower, upper int64) ([]ChatGPTStoredMessage, int, error) {
	if lower < 0 || upper <= lower {
		return nil, 0, errors.New("invalid ChatGPT period")
	}
	accountID := s.chatExportIDs(format, account, "_").account
	var unknown int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM chat_messages m JOIN chat_conversations c ON c.id=m.conversation_id WHERE c.account_id=? AND m.selected=1 AND m.role='user' AND m.time_known=0 AND m.text_digest!=''`, accountID).Scan(&unknown); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.evidence_id,m.conversation_id,m.text,c.title,m.timestamp_ms,m.ordinal FROM chat_messages m JOIN chat_conversations c ON c.id=m.conversation_id WHERE c.account_id=? AND m.selected=1 AND m.role='user' AND m.time_known=1 AND m.timestamp_ms>=? AND m.timestamp_ms<? ORDER BY m.conversation_id,m.ordinal`, accountID, lower, upper)
	if err != nil {
		return nil, unknown, err
	}
	defer rows.Close()
	var out []ChatGPTStoredMessage
	for rows.Next() {
		var m ChatGPTStoredMessage
		var body, title []byte
		if err = rows.Scan(&m.Evidence, &m.Conversation, &body, &title, &m.TimestampMS, &m.Ordinal); err != nil {
			return nil, unknown, err
		}
		m.Text, err = s.chatGPTOpen(body)
		if err != nil {
			return nil, unknown, err
		}
		m.Title, err = s.chatGPTOpen(title)
		if err != nil {
			return nil, unknown, err
		}
		m.Role = "user"
		m.Selected = true
		m.TimeKnown = true
		out = append(out, m)
	}
	return out, unknown, rows.Err()
}

// Nil resources mean unknown: the export supplies no verified execution
// interval or native usage counter.
type ChatGPTLinkReport struct {
	Evidence     string `json:"evidence"`
	Task         string `json:"task"`
	Title        string `json:"title,omitempty"`
	State        string `json:"state"`
	ExecutionMS  *int64 `json:"execution_ms"`
	NativeTokens *int64 `json:"native_tokens"`
}

func (s *Store) ChatGPTLinks(ctx context.Context, account, scope string) ([]ChatGPTLinkReport, error) {
	return s.ChatLinks(ctx, "chatgpt", account, scope)
}

func (s *Store) ChatLinks(ctx context.Context, format, account, scope string) ([]ChatGPTLinkReport, error) {
	if !digest(scope) {
		return nil, errors.New("invalid scope")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT m.evidence_id,l.task_id,p.semantic_state FROM chat_messages m JOIN chat_conversations c ON c.id=m.conversation_id JOIN sources so ON so.source_id=c.source_id AND so.status='complete' JOIN reconciliation_publications p ON p.evidence_id=m.evidence_id AND p.scope_id=? AND p.retired=0 AND p.source_id=c.source_id JOIN time_scopes sc ON sc.id=p.scope_id AND sc.last_completeness='complete' JOIN reconciliation_decisions d ON d.evidence_id=p.evidence_id AND d.scope_id=p.scope_id AND d.source_id=p.source_id AND d.candidate_set_id=p.candidate_set_id AND d.context_id=p.context_id JOIN reconciliation_links l ON l.decision_id=d.id JOIN attribution_tasks t ON t.id=l.task_id AND t.revision=l.task_revision WHERE c.account_id=? AND m.selected=1 AND p.semantic_state='assigned' AND EXISTS(SELECT 1 FROM `+authorizedTaskIDs+` te WHERE te.scope_id=p.scope_id AND te.task_id=l.task_id) ORDER BY m.evidence_id,l.task_id`, scope, s.chatExportIDs(format, account, "_").account)
	if err != nil {
		return nil, err
	}
	var out []ChatGPTLinkReport
	for rows.Next() {
		var r ChatGPTLinkReport
		if err = rows.Scan(&r.Evidence, &r.Task, &r.State); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	manual, err := s.db.QueryContext(ctx, `SELECT m.evidence_id,d.task_id FROM chat_messages m JOIN chat_conversations c ON c.id=m.conversation_id JOIN manual_decisions d ON d.obs_id=m.evidence_id AND d.action='confirm' JOIN time_scopes sc ON sc.id=? AND sc.last_completeness='complete' WHERE c.account_id=? AND m.selected=1 AND EXISTS(SELECT 1 FROM `+authorizedTaskIDs+` te WHERE te.scope_id=sc.id AND te.task_id=d.task_id) ORDER BY m.evidence_id,d.task_id`, scope, s.chatExportIDs(format, account, "_").account)
	if err != nil {
		return nil, err
	}
	for manual.Next() {
		var r ChatGPTLinkReport
		if err = manual.Scan(&r.Evidence, &r.Task); err != nil {
			manual.Close()
			return nil, err
		}
		r.State = "manual"
		out = append(out, r)
	}
	if err = manual.Err(); err != nil {
		manual.Close()
		return nil, err
	}
	manual.Close()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Evidence != out[j].Evidence {
			return out[i].Evidence < out[j].Evidence
		}
		return out[i].Task < out[j].Task
	})
	unique := out[:0]
	for _, r := range out {
		if len(unique) > 0 && unique[len(unique)-1].Evidence == r.Evidence && unique[len(unique)-1].Task == r.Task {
			if r.State == "manual" {
				unique[len(unique)-1] = r
			}
			continue
		}
		unique = append(unique, r)
	}
	return unique, nil
}
