package ai

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

// LocalCodexSources discovers every distinct transcript path, including resumes
// and archived copies with the same native session ID. Each path has its own cursor.
func LocalCodexSources(ctx context.Context) ([]LocalActivitySource, error) {
	ctx = context.WithValue(ctx, wslHomesKey{}, wslHomes(ctx))
	roots, err := codexRoots(ctx)
	if err != nil {
		return nil, errors.New("Codex source discovery failed")
	}
	return localCodexSourcesFromRoots(ctx, roots)
}

// Discovery inspects filesystem metadata only; transcript content and native
// session IDs are intentionally not consulted. Never expose paths in errors.
func localCodexSourcesFromRoots(ctx context.Context, roots []string) ([]LocalActivitySource, error) {
	var sources []LocalActivitySource
	seen := make(map[string]bool)
	failed := errors.New("Codex source discovery failed")
	for _, root := range roots {
		for _, dir := range []string{"sessions", "archived_sessions"} {
			if err := ctx.Err(); err != nil {
				return nil, failed
			}
			base := filepath.Join(root, dir)
			info, err := os.Lstat(base)
			if os.IsNotExist(err) && aiDiscoveryPathAbsent(base) {
				continue
			}
			if err != nil {
				return nil, failed
			}
			if info.Mode()&os.ModeSymlink != 0 {
				base, err = filepath.EvalSymlinks(base)
				if err != nil {
					return nil, failed
				}
				info, err = os.Stat(base)
				if err != nil {
					return nil, failed
				}
			}
			if !info.IsDir() {
				return nil, failed
			}
			err = filepath.WalkDir(base, func(path string, entry os.DirEntry, walkErr error) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if walkErr != nil {
					return walkErr
				}
				if entry.IsDir() {
					return nil
				}
				// WalkDir does not descend into symlinked subdirectories.
				// Fail rather than reporting an incomplete source set as complete.
				if entry.Type()&os.ModeSymlink != 0 {
					info, err := os.Stat(path)
					if err != nil {
						return err
					}
					if info.IsDir() {
						return failed
					}
				}
				if filepath.Ext(path) != ".jsonl" {
					return nil
				}
				info, err := os.Stat(path)
				if err != nil {
					return err
				}
				if !info.Mode().IsRegular() {
					return failed
				}
				absolute, err := filepath.Abs(path)
				if err != nil {
					return err
				}
				canonical, err := filepath.EvalSymlinks(absolute)
				if err != nil {
					return err
				}
				if !seen[canonical] {
					seen[canonical] = true
					// Persisted SourceID derives from Path; use the canonical
					// target regardless of which root alias was visited first.
					sources = append(sources, LocalActivitySource{Harness: "codex", Type: "jsonl", Path: canonical})
				}
				return nil
			})
			if err != nil {
				return nil, failed
			}
		}
	}
	return sources, nil
}

type localCodexLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Type       string              `json:"type"`
		Role       string              `json:"role"`
		TurnID     string              `json:"turn_id"`
		Model      optionalModel       `json:"model"`
		ResponseID string              `json:"response_id"`
		ThreadID   string              `json:"thread_id"`
		SessionID  string              `json:"session_id"`
		RootTurn   string              `json:"root_turn_id"`
		Response   *localCodexCounters `json:"usage"`
		Effort     optionalModel       `json:"effort"`
		Reasoning  json.RawMessage     `json:"reasoning"`
		Settings   json.RawMessage     `json:"thread_settings"`
		DurationMS *int64              `json:"duration_ms"`
		Latest     *struct {
			Thread *localCodexCounters `json:"thread_token_usage"`
		} `json:"latest_token_usage_record"`
		Info *struct {
			Total *localCodexCounters `json:"total_token_usage"`
			Last  *localCodexCounters `json:"last_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

type localCodexCounters struct {
	Input      *int64 `json:"input_tokens"`
	Cached     *int64 `json:"cached_input_tokens"`
	CacheWrite *int64 `json:"cache_write_input_tokens"`
	Output     *int64 `json:"output_tokens"`
	Reasoning  *int64 `json:"reasoning_output_tokens"`
}

// ReadLocalCodexSource reads only complete new lines and projects explicit
// metadata. It never retains or logs transcript bytes, message/tool content,
// cwd, or credentials. A malformed complete line blocks the cursor; no later
// evidence is silently skipped. Lifecycle records are raw boundary evidence,
// not inferred intervals: repeated or contradictory starts/ends are preserved
// for the coordinator to classify as conflicts.
func ReadLocalCodexSource(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor) (LocalActivityRead, error) {
	return readLocalCodexSourceWithReader(ctx, source, cursor, func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithProofCodex(ctx, path, cursor, onLine, defaultClockoliJSONLBudget(), maxTranscriptLineSize, ClockoliJSONLVerification{}, nil, true)
	})
}

// ReadLocalCodexSourceVerified requires a complete prefix proof produced by
// VerifyClockoliJSONLPrefixChunk for this cursor and authentication key.
// A stale or forged proof fails closed; no records are returned.
func ReadLocalCodexSourceVerified(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, proof ClockoliJSONLVerification, key []byte) (LocalActivityRead, error) {
	return ReadLocalCodexSourceVerifiedWithBudget(ctx, source, cursor, proof, key, defaultClockoliJSONLBudget().Bytes)
}

// ReadLocalCodexSourceVerifiedWithBudget projects at most maxNewBytes of new
// complete JSONL lines (1..32 MiB) and at most 10,000 records.
// A full page may stream one larger projected tool or compaction line. The caller
// must commit the returned cursor and records together; a budget stop is
// partial and retryable. Prefix proof validation is unchanged.
func ReadLocalCodexSourceVerifiedWithBudget(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, proof ClockoliJSONLVerification, key []byte, maxNewBytes int64) (LocalActivityRead, error) {
	budget := defaultClockoliJSONLBudget()
	if maxNewBytes < 1 || maxNewBytes > budget.Bytes {
		return LocalActivityRead{}, errors.New("invalid Codex read budget")
	}
	budget.Bytes = maxNewBytes
	reader := func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithProofCodex(ctx, path, cursor, onLine, budget, maxTranscriptLineSize, proof, key, true)
	}
	return readLocalCodexSourceWithReaderAndBudget(ctx, source, cursor, reader, budget)
}

// The reader parameter permits a deterministic source replacement at the
// metadata/read boundary without process-wide hooks.
func readLocalCodexSourceWithReader(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, reader func(context.Context, string, ClockoliJSONLCursor, func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error)) (LocalActivityRead, error) {
	return readLocalCodexSourceWithReaderAndBudget(ctx, source, cursor, reader, defaultClockoliJSONLBudget())
}

func readLocalCodexSourceWithReaderAndBudget(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, reader func(context.Context, string, ClockoliJSONLCursor, func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error), budget clockoliJSONLBudget, committed ...bool) (LocalActivityRead, error) {
	var out LocalActivityRead
	if source.Harness != "codex" || source.Type != "jsonl" || source.Path == "" {
		return out, errors.New("invalid Codex source")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}

	// The first line is a bounded metadata peek, never part of the cursor.
	// Resume reads still need the native session and fork creation boundary.
	fh, err := openClockoliSource(source.Path)
	if err != nil {
		return out, errors.New("open Codex source failed")
	}
	defer fh.Close() //nolint:errcheck,gosec
	peekInfo, err := fh.Stat()
	if err != nil {
		return out, errors.New("stat Codex source failed")
	}
	first, peekErr := bufio.NewReader(io.LimitReader(fh, maxTranscriptLineSize+1)).ReadBytes('\n')
	if peekErr != nil && !errors.Is(peekErr, io.EOF) {
		return out, errors.New("read Codex metadata failed")
	}
	if len(first) > maxTranscriptLineSize {
		return out, ErrClockoliJSONLLineTooLong
	}
	var meta codexSessionMeta
	if len(first) > 0 && first[len(first)-1] == '\n' {
		// Let the source callback reject malformed JSON and preserve its normal
		// partial-cursor semantics instead of leaking decoder error text.
		_ = json.Unmarshal(first, &meta)
	}
	var session codexSessionState
	(Codex{}).updateSessionInfo(&session, &meta)
	owner := firstNonEmptyString(session.parentID, session.id)
	index, _ := ctx.Value(codexIndexKey{}).(*CodexIndex)
	projectLine := func(start int64, reset bool, line []byte) error {
		if index != nil && reset && start == 0 {
			*index = CodexIndex{}
		}
		if session.internal {
			return nil
		}
		var event localCodexLine
		if json.Unmarshal(line, &event) != nil {
			return errors.New("invalid Codex record")
		}
		if index != nil {
			index.observe(event, start, len(line))
		}
		if event.Timestamp.IsZero() || (session.parentID != "" && !session.created.IsZero() && event.Timestamp.Before(session.created)) {
			return nil
		}
		record := LocalActivityRecord{Offset: start, SessionID: session.id, OwnerID: owner, Timestamp: event.Timestamp}
		switch {
		case event.Type == "event_msg" && event.Payload.TurnID != "" && event.Payload.Type == "task_started":
			record.Kind, record.Status = "task_started", "started"
			record.TurnID, record.NativeKey = event.Payload.TurnID, event.Payload.TurnID
		case event.Type == "event_msg" && event.Payload.TurnID != "" && event.Payload.Type == "task_complete":
			record.Kind, record.Status = "task_complete", "completed"
			record.DurationMS = event.Payload.DurationMS
			record.TurnID, record.NativeKey = event.Payload.TurnID, event.Payload.TurnID
		case event.Type == "event_msg" && event.Payload.TurnID != "" && event.Payload.Type == "turn_aborted":
			record.Kind, record.Status = "turn_aborted", "aborted"
			record.DurationMS = event.Payload.DurationMS
			record.TurnID, record.NativeKey = event.Payload.TurnID, event.Payload.TurnID
		case event.Type == "event_msg" && event.Payload.Type == "token_count" && event.Payload.Info != nil:
			counters := event.Payload.Info.Total
			semantics := "cumulative"
			if counters == nil || counters.Input == nil || counters.Output == nil {
				counters, semantics = event.Payload.Info.Last, "delta"
			}
			if counters == nil {
				return nil
			}
			usage, valid := localCodexUsage(counters, semantics)
			if !valid {
				return errors.New("invalid Codex usage")
			}
			// Equal-valued last_token_usage deltas can be distinct events.
			// Preserve source offsets; the coordinator must not infer an exact
			// aggregate by value-based deduplication.
			record.Kind, record.Usage = "token_count", usage
			if len(committed) > 0 && committed[0] && semantics == "cumulative" && event.Payload.Info.Last != nil && reflect.DeepEqual(counters, event.Payload.Info.Last) {
				record.Status = "initial-counter"
			}
		case event.Type == "event_msg" && event.Payload.Type == "item_completed" && len(committed) > 0 && committed[0]:
			var msg struct {
				Payload struct {
					Item struct {
						Type    string
						Content []struct{ Type, Text string }
					}
				}
			}
			if json.Unmarshal(line, &msg) != nil || msg.Payload.Item.Type != "UserMessage" || event.Payload.TurnID == "" {
				return nil
			}
			record.Kind = "user_receipt"
			record.TurnID = event.Payload.TurnID
			record.NodeID = codexMessageDigest(msg.Payload.Item.Content)
		case event.Type == "event_msg" && event.Payload.Type == "user_message":
			record.Kind, record.Role = "message", "user"
		case event.Type == "event_msg" && event.Payload.Type == "agent_message":
			record.Kind, record.Role = "message", "assistant"
		case event.Type == "response_item" && event.Payload.Type == "message" && (event.Payload.Role == "user" || event.Payload.Role == "assistant"):
			record.Kind, record.Role = "message", event.Payload.Role
			if record.Role == "user" {
				// Codex Desktop adds separate environment and reply envelopes inside
				// a turn. Keep the observations, but they are not new instructions.
				var msg struct {
					Payload struct{ Content []struct{ Type, Text string } }
				}
				if json.Unmarshal(line, &msg) == nil {
					record.ContextOnly = codexContextOnly(msg.Payload.Content)
					if len(committed) > 0 && committed[0] {
						record.NodeID = codexMessageDigest(msg.Payload.Content)
						if len(msg.Payload.Content) > 0 && contextSuffix(msg.Payload.Content[1:]) && msg.Payload.Content[0].Type == "input_text" {
							body := strings.TrimSpace(msg.Payload.Content[0].Text)
							for _, tag := range []string{"recommended_plugins", "turn_aborted"} {
								if strings.HasPrefix(body, "<"+tag+">") && strings.HasSuffix(body, "</"+tag+">") {
									record.ContextOnly = true
								}
							}
						}
						if len(msg.Payload.Content) > 0 && contextSuffix(msg.Payload.Content[1:]) && strings.HasPrefix(msg.Payload.Content[0].Text, "# AGENTS.md instructions for ") && strings.Contains(msg.Payload.Content[0].Text, "<INSTRUCTIONS>") && strings.HasSuffix(strings.TrimSpace(msg.Payload.Content[0].Text), "</INSTRUCTIONS>") {
							record.ContextOnly = true
						}
						record.TurnID = event.Payload.TurnID
					}
				}
			}
		case event.Type == "turn_context" && len(committed) > 0 && committed[0]:
			if event.Payload.TurnID == "" || string(event.Payload.Model) == "" || owner != session.id {
				return nil
			}
			record.Kind, record.TurnID, record.Model = "turn_context", event.Payload.TurnID, string(event.Payload.Model)

			record.Effort = string(event.Payload.Effort)
		case len(committed) > 0 && committed[0] && owner == session.id &&
			(event.Type == "event_msg" && event.Payload.Type == "thread_settings_applied" ||
				event.Type == "response_item" && event.Payload.Type == "configuration_update"):
			// A root thread snapshot records the persistent preference for
			// future turns. Active steps have their own settings and emit
			// configuration_update or a new turn context when they change.
			if event.Type == "event_msg" && event.Payload.TurnID == "" && event.Payload.ThreadID == session.id {
				return nil
			}
			record.Kind, record.TurnID = "reasoning_update", event.Payload.TurnID
			if event.Type == "response_item" {
				var setting struct {
					Effort optionalModel `json:"effort"`
				}
				if json.Unmarshal(event.Payload.Reasoning, &setting) == nil {
					record.Effort = string(setting.Effort)
				}
			} else {
				var setting struct {
					Model  optionalModel `json:"model"`
					Effort optionalModel `json:"reasoning_effort"`
				}
				if json.Unmarshal(event.Payload.Settings, &setting) == nil {
					record.Model, record.Effort = string(setting.Model), string(setting.Effort)
				}
			}

		case event.Type == "token_usage_record" && len(committed) > 0 && committed[0]:
			// Project response identifiers only in the authenticated measurement
			// pass, never as additional events in the normal counter stream.
			p := event.Payload
			if p.TurnID == "" || session.id == "" || owner != session.id || p.ThreadID != session.id ||
				(p.SessionID != "" && p.SessionID != session.id) || (p.RootTurn != "" && p.RootTurn != p.TurnID) {
				return nil
			}
			var usage *LocalActivityUsage
			if p.ResponseID != "" && len(p.ResponseID) <= 512 && p.Response != nil {
				validated, ok := localCodexUsage(p.Response, "delta")
				if ok && validated.Input != nil && validated.Output != nil {
					usage = validated
				}
			}
			if usage == nil && len(committed) < 2 {
				return errors.New("invalid Codex response")
			}
			record.Model = string(p.Model)
			record.Kind, record.TurnID, record.NativeKey, record.Usage = "token_usage_record", p.TurnID, p.ResponseID, usage
		case event.Type == "compacted":
			// A compacted record is a native snapshot, not a replay of its
			// replacement_history. Preserve it separately so the coordinator
			// can reconcile the thread counters without double-counting turns.
			record.Kind = "compacted"
			if event.Payload.Latest != nil && event.Payload.Latest.Thread != nil {
				usage, valid := localCodexUsage(event.Payload.Latest.Thread, "cumulative")
				if !valid {
					return errors.New("invalid Codex usage")
				}
				record.Usage = usage
			}
		default:
			return nil
		}
		if len(out.Records) >= budget.Records {
			return ErrClockoliJSONLBudget
		}
		out.Records = append(out.Records, record)
		return nil
	}
	read, err := reader(ctx, source.Path, cursor, projectLine)
	// The JSONL reader validates its own opened handle, but the metadata
	// peek is a separate open. SameFile catches replacement, while comparing
	// the bounded first line catches an in-place metadata rewrite on that inode.
	// A later external write after this final check remains a normal TOCTOU
	// boundary; a retry will read the changed source from its cursor.
	changed := errors.New("Codex source changed during read")
	atPath, pathErr := os.Stat(source.Path)
	if pathErr != nil || !os.SameFile(peekInfo, atPath) {
		return LocalActivityRead{Partial: true}, changed
	}
	if _, seekErr := fh.Seek(0, io.SeekStart); seekErr != nil {
		return LocalActivityRead{Partial: true}, changed
	}
	current, readErr := bufio.NewReader(io.LimitReader(fh, maxTranscriptLineSize+1)).ReadBytes('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return LocalActivityRead{Partial: true}, changed
	}
	atPath, pathErr = os.Stat(source.Path)
	if pathErr != nil || !os.SameFile(peekInfo, atPath) || !bytes.Equal(first, current) {
		return LocalActivityRead{Partial: true}, changed
	}
	out.Cursor, out.Reset, out.Partial = read.Cursor, read.Reset, read.Partial
	out.Verification = read.Verification
	if err != nil && read.Cursor == (ClockoliJSONLCursor{}) {
		// The reader invalidated its snapshot (or never opened a source).
		out.Records = nil
	}
	return out, err
}

func localCodexUsage(c *localCodexCounters, semantics string) (*LocalActivityUsage, bool) {
	for _, n := range []*int64{c.Input, c.Cached, c.CacheWrite, c.Output, c.Reasoning} {
		if n != nil && *n < 0 {
			return nil, false
		}
	}
	if c.Input != nil && c.Cached != nil && *c.Cached > *c.Input {
		return nil, false
	}
	if c.Reasoning != nil && c.Output != nil && *c.Reasoning > *c.Output {
		return nil, false
	}
	usage := &LocalActivityUsage{Semantics: semantics, CachedInput: c.Cached, CacheWrite: c.CacheWrite, Output: c.Output, Reasoning: c.Reasoning}
	if c.Input != nil {
		input := *c.Input
		if c.Cached != nil {
			input -= *c.Cached
		}
		usage.Input = &input
	}
	return usage, true
}

func contextSuffix(parts []struct{ Type, Text string }) bool {
	for _, p := range parts {
		if p.Type != "input_text" || !strings.HasPrefix(p.Text, "<environment_context>") || !strings.HasSuffix(strings.TrimSpace(p.Text), "</environment_context>") {
			return false
		}
	}
	return true
}

// Used only in memory during a verified resource pass. No text is stored.
func codexMessageDigest(parts []struct{ Type, Text string }) string {
	if len(parts) == 0 {
		return ""
	}
	var filtered []struct{ Type, Text string }
	images := 0
	for _, p := range parts {
		if p.Type == "input_image" || p.Type == "local_image" || p.Type == "image" {
			images++
			continue
		}
		if strings.HasPrefix(p.Text, "<image name=") && strings.HasSuffix(p.Text, ">") || p.Text == "</image>" {
			continue
		}
		filtered = append(filtered, p)
	}
	if len(filtered) == 0 {
		return ""
	}
	parts = filtered
	for i, p := range parts {
		if p.Type != "text" && p.Type != "input_text" || p.Text == "" {
			return ""
		}
		parts[i].Type = "text"
	}
	b, _ := json.Marshal([]any{parts, images})
	h := sha256.Sum256(b)
	return string(h[:])
}

// An empty desktop image envelope can supplement an existing instruction
// in the same turn. Additional user text or unknown parts remain boundaries.
func codexContextOnly(parts []struct{ Type, Text string }) bool {
	if len(parts) == 0 || parts[0].Type != "input_text" {
		return false
	}
	text := strings.TrimSpace(parts[0].Text)
	if len(parts) == 1 {
		return strings.HasPrefix(text, "<environment_context>") && strings.HasSuffix(text, "</environment_context>") || strings.HasPrefix(text, "<send_user_message_question_reply>") && strings.HasSuffix(text, "</send_user_message_question_reply>")
	}
	if !strings.HasPrefix(text, "# Files mentioned by the user:") || !strings.Contains(text, "Image attachment: true") || !strings.HasSuffix(text, "## My request:") || strings.Count(text, "## My request:") != 1 || (len(parts)-1)%3 != 0 {
		return false
	}
	for i := 1; i < len(parts); i += 3 {
		first := strings.TrimSpace(parts[i].Text)
		if parts[i].Type != "input_text" || !strings.HasPrefix(first, "<image name=") || strings.Count(first, ">") != 1 || !strings.HasSuffix(first, ">") || parts[i+1].Type != "input_image" || parts[i+2].Type != "input_text" || strings.TrimSpace(parts[i+2].Text) != "</image>" {
			return false
		}
	}
	return true
}

// Read only the committed range. The caller must authenticate the final
// cursor digest before using any boundaries. Appended turns are outside it.
func ReadCodexCommittedPage(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, through int64) (LocalActivityRead, error) {
	if through <= cursor.Offset || cursor.Offset < 0 {
		return LocalActivityRead{}, errors.New("invalid committed Codex range")
	}
	b := defaultClockoliJSONLBudget()
	if f, e := openClockoliSource(source.Path); e == nil {
		defer f.Close()
		if idx := IndexedCodex(f, true); idx != nil && idx.info.Size() == through {
			return readLocalCodexSourceWithReaderAndBudget(ctx, source, cursor, func(ctx context.Context, _ string, prev ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
				result := ClockoliJSONLReadResult{Cursor: prev}
				result.Cursor.SourceSize = through
				pos := sort.Search(len(idx.index.locations), func(j int) bool { return idx.index.locations[j][1] >= prev.Offset })
				idx.pos = pos
				for idx.pos < len(idx.index.locations) {
					if err := ctx.Err(); err != nil {
						return ClockoliJSONLReadResult{}, err
					}
					if idx.pos-pos == b.Records {
						result.Cursor.Offset = idx.index.locations[idx.pos][1]
						result.Partial = true
						if _, e := idx.Digest(); e != nil {
							return ClockoliJSONLReadResult{}, e
						}
						return result, ErrClockoliJSONLBudget
					}
					_, start, line, err := idx.Next()
					if err != nil {
						return ClockoliJSONLReadResult{}, err
					}
					if e := onLine(start, false, line); e != nil {
						return ClockoliJSONLReadResult{}, e
					}
				}
				digest, err := idx.Digest()
				result.Cursor.Offset = through
				result.Cursor.PrefixSHA256 = digest
				return result, err
			}, b, true)
		}
	}
	b.Bytes = min(b.Bytes, through-cursor.Offset)
	return readLocalCodexSourceWithReaderAndBudget(ctx, source, cursor, func(ctx context.Context, path string, prev ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithProofCodex(ctx, path, prev, onLine, b, maxTranscriptLineSize, ClockoliJSONLVerification{}, nil, true)
	}, b, true)
}

// ReadCodexCommittedPrefix projects resources in one authenticated pass over
// the same prefix as attribution. It never replays the prefix once per page.
func ReadCodexCommittedPrefix(ctx context.Context, source LocalActivitySource, prefix *CommittedJSONL) (LocalActivityRead, error) {
	if prefix == nil || prefix.path != source.Path {
		return LocalActivityRead{}, ErrCommittedJSONLChanged
	}
	budget := defaultClockoliJSONLBudget()
	// Unlike raw bytes, projected records are retained only to reconstruct
	// source order. Cap them independently of journal size.
	budget.Records = 250000
	return readLocalCodexSourceWithReaderAndBudget(ctx, source, ClockoliJSONLCursor{},
		func(ctx context.Context, _ string, _ ClockoliJSONLCursor, visit func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
			err := prefix.Walk(ctx, true, func(off int64, raw []byte) error { return visit(off, false, raw) })
			if err != nil {
				return ClockoliJSONLReadResult{}, err
			}
			return ClockoliJSONLReadResult{Cursor: prefix.cursor}, nil
		}, budget, true, true)
}
