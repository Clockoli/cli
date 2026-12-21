package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/activitysegment"
	"github.com/Clockoli/cli/internal/attribution"
)

// CodexDirectUserRecord is transient source-order evidence. Text contains only
// sanitized direct-user excerpts and is never serialized; native IDs and paths
// are also excluded from JSON. A caller must retain the accepted source prefix
// across batches and discard it on Reset before classifying turns.
type CodexDirectUserRecord struct {
	Offset           int64    `json:"-"`
	TimestampMS      int64    `json:"-"`
	SessionID        string   `json:"-"`
	TurnID           string   `json:"-"`
	Kind             string   `json:"kind"`
	Text             string   `json:"-"`
	ActionReferences []string `json:"-"`
	Truncated        bool     `json:"truncated,omitempty"`
}
type CodexDirectUserRead struct {
	Records []CodexDirectUserRecord `json:"records"`
	Cursor  ClockoliJSONLCursor     `json:"-"`
	Reset   bool                    `json:"reset"`
	Partial bool                    `json:"partial"`
}
type CodexDirectUserContext struct {
	Offset           int64    `json:"-"`
	TimestampMS      int64    `json:"-"`
	SessionID        string   `json:"-"`
	TurnID           string   `json:"-"`
	Text             string   `json:"-"`
	ActionReferences []string `json:"-"`
	Duplicate        bool     `json:"-"`
	Status           string   `json:"status"`
	Truncated        bool     `json:"truncated,omitempty"`
}

// CodexDirectUserContexts associates retained native event order through the
// lifecycle segmenter. Unclosed, aborted and conflicting turns remain distinct;
// an orphan message never inherits an adjacent turn by timestamp.
func CodexDirectUserContexts(sourceID string, records []CodexDirectUserRecord) []CodexDirectUserContext {
	return codexDirectUserContexts(sourceID, records, false)
}

// CodexDirectUserContextsIncludingEchoes preserves the collector's separate
// observation identities. Duplicate source events remain marked so a caller
// can explicitly abstain without counting one human request twice.
func CodexDirectUserContextsIncludingEchoes(sourceID string, records []CodexDirectUserRecord) []CodexDirectUserContext {
	return codexDirectUserContexts(sourceID, records, true)
}

func codexDirectUserContexts(sourceID string, records []CodexDirectUserRecord, includeEchoes bool) []CodexDirectUserContext {
	events := make([]activitysegment.Event, 0, len(records))
	for _, r := range records {
		role := ""
		if r.Kind == "message" {
			role = "user"
		}
		events = append(events, activitysegment.Event{SourceID: sourceID, SessionID: r.SessionID, ID: strconv.FormatInt(r.Offset, 10), Kind: r.Kind, Role: role, TurnID: r.TurnID})
	}
	segmented := activitysegment.Codex(events)
	var out []CodexDirectUserContext
	seen := make(map[string]bool)
	for i, r := range records {
		if r.Kind != "message" || !includeEchoes && r.Text == "" {
			continue
		}
		// Native event_msg and response_item can echo the same user input.
		// Deduplicate only within a reliably associated turn; an orphan
		// message cannot be assumed to belong to its timestamp neighbor.
		if segmented[i].TurnID != "" {
			key := r.SessionID + "\x00" + segmented[i].TurnID + "\x00" + r.Text + "\x00" + strings.Join(r.ActionReferences, "\x00")
			if seen[key] {
				if includeEchoes {
					out = append(out, CodexDirectUserContext{Offset: r.Offset, TimestampMS: r.TimestampMS, SessionID: r.SessionID, TurnID: segmented[i].TurnID, Duplicate: true, Status: segmented[i].Status})
				}
				continue
			}
			seen[key] = true
		}
		out = append(out, CodexDirectUserContext{Offset: r.Offset, TimestampMS: r.TimestampMS, SessionID: r.SessionID, TurnID: segmented[i].TurnID, Text: r.Text, ActionReferences: r.ActionReferences, Status: segmented[i].Status, Truncated: r.Truncated})
	}
	return out
}

// ReadCodexDirectUserContext reads only the explicit source. No discovery,
// inference or recursive filesystem access occurs. Never persist the transient
// text or native IDs; only a separately reviewed, allowlisted derived signal
// may leave process memory. Commit accepted records and cursor atomically.
func ReadCodexDirectUserContext(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor) (CodexDirectUserRead, error) {
	return readCodexDirectUserContextWithReader(ctx, source, cursor, func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithProofCodex(ctx, path, cursor, onLine, defaultClockoliJSONLBudget(), maxTranscriptLineSize, ClockoliJSONLVerification{}, nil, true)
	})
}
func readCodexDirectUserContextWithReader(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, reader func(context.Context, string, ClockoliJSONLCursor, func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error)) (CodexDirectUserRead, error) {
	var out CodexDirectUserRead
	if source.Harness != "codex" || source.Type != "jsonl" || source.Path == "" || reader == nil {
		return out, errors.New("invalid Codex text source")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	fh, err := openClockoliSource(source.Path)
	if err != nil {
		return out, errors.New("open Codex text source failed")
	}
	defer fh.Close() //nolint:errcheck,gosec
	info, err := fh.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return out, errors.New("invalid Codex text source")
	}
	first, peekErr := bufio.NewReader(io.LimitReader(fh, maxTranscriptLineSize+1)).ReadBytes('\n')
	if peekErr != nil && !errors.Is(peekErr, io.EOF) {
		return out, errors.New("read Codex text metadata failed")
	}
	if len(first) > maxTranscriptLineSize {
		return CodexDirectUserRead{Partial: true}, ErrClockoliJSONLLineTooLong
	}
	// A partial first line is handled by the JSONL reader without inventing a
	// session; a missing/malformed complete header blocks publication.
	var meta codexSessionMeta
	metaValid := len(first) > 0 && first[len(first)-1] == '\n' && json.Unmarshal(first, &meta) == nil && meta.Type == "session_meta" && meta.Payload != nil
	var session codexSessionState
	(Codex{}).updateSessionInfo(&session, &meta)
	var sourceName string
	sourceOK := metaValid && json.Unmarshal(meta.Payload.Source, &sourceName) == nil && (sourceName == "vscode" || sourceName == "cli" || sourceName == "appServer")
	allowed := sourceOK && session.id != "" && session.parentID == "" && !session.internal
	// Keep the source callback extremely narrow: no assistant or tool content,
	// and no copied continuation or synthetic user-role rows are projected.
	onLine := func(start int64, _ bool, line []byte) error {
		var event struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
			Payload   struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				TurnID  string `json:"turn_id"`
				Message string `json:"message"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if start == 0 && !metaValid {
			return errors.New("invalid Codex text metadata")
		}
		if json.Unmarshal(line, &event) != nil {
			return errors.New("invalid Codex text record")
		}
		if !allowed {
			return nil
		}
		if event.Timestamp.IsZero() || event.Timestamp.UnixMilli() < 0 {
			return errors.New("invalid Codex text timestamp")
		}
		r := CodexDirectUserRecord{Offset: start, TimestampMS: event.Timestamp.UnixMilli(), SessionID: session.id}
		switch {
		case event.Type == "event_msg" && (event.Payload.Type == "task_started" || event.Payload.Type == "task_complete" || event.Payload.Type == "turn_aborted"):
			r.Kind, r.TurnID = event.Payload.Type, event.Payload.TurnID
		case event.Type == "response_item" && event.Payload.Type == "message" && event.Payload.Role == "user":
			r.Kind = "message"
			if len(event.Payload.Content) != 1 || event.Payload.Content[0].Type != "input_text" {
				break // Non-text input has an identity but no safe excerpt.
			}
			if codexExcludedUserText(event.Payload.Content[0].Text) {
				break // Keep the collector identity, never the synthetic text.
			}
			r.Text, r.ActionReferences, r.Truncated = codexDirectExcerptWithRefs(event.Payload.Content[0].Text)
		case event.Type == "event_msg" && event.Payload.Type == "user_message":
			r.Kind = "message"
			if codexExcludedUserText(event.Payload.Message) {
				break
			}
			r.Text, r.ActionReferences, r.Truncated = codexDirectExcerptWithRefs(event.Payload.Message)
		default:
			return nil
		}
		// Keep a validated direct-user event even when all its text was
		// withheld by excerpt selection. The reconciliation path records an
		// explicit no-evidence abstention, while the lexical index omits it.
		out.Records = append(out.Records, r)
		return nil
	}
	read, readErr := reader(ctx, source.Path, cursor, onLine)
	// Metadata was opened separately from the cursor reader. Verify it still
	// describes the same physical source and identical header after the read.
	changed := errors.New("Codex text source changed during read")
	atPath, pathErr := os.Stat(source.Path)
	if pathErr != nil || !os.SameFile(info, atPath) {
		return CodexDirectUserRead{Partial: true}, changed
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return CodexDirectUserRead{Partial: true}, changed
	}
	current, currentErr := bufio.NewReader(io.LimitReader(fh, maxTranscriptLineSize+1)).ReadBytes('\n')
	atPath, pathErr = os.Stat(source.Path)
	if (currentErr != nil && !errors.Is(currentErr, io.EOF)) || pathErr != nil || !os.SameFile(info, atPath) || !bytes.Equal(first, current) {
		return CodexDirectUserRead{Partial: true}, changed
	}
	out.Cursor, out.Reset, out.Partial = read.Cursor, read.Reset, read.Partial
	if readErr != nil && read.Cursor == (ClockoliJSONLCursor{}) {
		out.Records = nil
		out.Partial = true
	}
	return out, readErr
}

// Select informative clauses across the whole direct request without a
// language-specific verb list. Code fences and quoted blocks are not direct
// instructions; short inline identifiers and quoted errors remain searchable.
func codexDirectExcerpt(text string) (string, bool) {
	result, _, partial := codexDirectExcerptWithRefs(text)
	return result, partial
}

func codexExcludedUserText(text string) bool {
	marker := strings.ToLower(strings.TrimSpace(text))
	return syntheticHermesUser(text) || strings.HasPrefix(marker, "[async delegation batch complete") || strings.HasPrefix(marker, "[context compaction")
}

func codexDirectExcerptWithRefs(text string) (string, []string, bool) {
	if codexExcludedUserText(text) || text == "" || !utf8.ValidString(text) {
		return "", nil, false
	}
	type clause struct {
		text  string
		score int
		order int
	}
	var candidates []clause
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || trimmed == "" || strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "<") || strings.HasPrefix(trimmed, "at ") || strings.HasPrefix(trimmed, "Traceback") || strings.HasPrefix(trimmed, "Error:") {
			continue
		}
		// Do not mistake inline `module.member` for a standalone code block.
		if strings.HasPrefix(trimmed, "$") || strings.HasPrefix(line, "    ") || strings.Contains(trimmed, "};") {
			continue
		}
		runes := []rune(trimmed)
		add := func(s string) {
			s = strings.TrimSpace(s)
			if s == "" {
				return
			}
			words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
			seen := make(map[string]bool)
			for _, word := range words {
				seen[word] = true
			}
			if len(seen) == 0 {
				return
			}
			score := len(seen)*10 + min(len([]rune(s)), 200)/10
			if len(attribution.ExtractActionReferences(s)) > 0 {
				score += 1000 // Protect exact references from boilerplate truncation.
			}
			candidates = append(candidates, clause{text: s, score: score, order: len(candidates)})
		}
		start := 0
		for i, c := range runes {
			// A period inside an identifier is not a sentence boundary.
			if c == '。' || (c == '.' || c == '?' || c == '!' || c == ';') && (i+1 == len(runes) || unicode.IsSpace(runes[i+1])) {
				add(string(runes[start : i+1]))
				start = i + 1
			}
		}
		if start < len(runes) {
			add(string(runes[start:]))
		}
	}
	if fenced { // An unterminated fence has an ambiguous boundary: fail closed.
		return "", nil, true
	}
	if len(candidates) == 0 {
		return "", nil, false
	}
	// Repeated boilerplate must not consume the entire excerpt budget.
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].score > candidates[j].score })
	selected := make([]clause, 0, 3)
	seen := make(map[string]bool)
	for _, candidate := range candidates {
		if seen[candidate.text] {
			continue
		}
		seen[candidate.text] = true
		selected = append(selected, candidate)
		if len(selected) == 3 {
			break
		}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].order < selected[j].order })
	partial := len(candidates) != len(selected)
	parts := make([]string, 0, len(selected))
	for _, candidate := range selected {
		runes := []rune(candidate.text)
		if len(runes) > 320 {
			runes = runes[:320]
			partial = true
		}
		parts = append(parts, string(runes))
	}
	// Preserve selected-clause boundaries so the downstream task-scope gate
	// can discard unrelated clauses instead of forwarding the whole excerpt.
	joined := strings.Join(parts, "\n")
	if utf8.RuneCountInString(joined) > 1024 {
		partial = true
	}
	return strings.TrimSpace(attribution.SanitizeDirectUser(joined, 1024)), attribution.ExtractActionReferences(joined), partial
}
