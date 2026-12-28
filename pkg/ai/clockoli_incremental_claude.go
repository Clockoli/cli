package ai

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LocalClaudeSources discovers the complete history, including older resumed
// sessions. Paths are transient read targets and never part of persisted JSON.
func LocalClaudeSources(ctx context.Context) ([]LocalActivitySource, error) {
	dirs, err := claudeConfigDirs(ctx)
	if err != nil {
		return nil, errors.New("Claude source discovery failed")
	}
	return localClaudeSourcesFromDirs(ctx, dirs, func(entry os.DirEntry) (os.FileInfo, error) { return entry.Info() })
}

// Discovery uses metadata only. The injected Info operation permits a
// deterministic failure test without depending on filesystem permissions.
func localClaudeSourcesFromDirs(ctx context.Context, dirs []string, entryInfo func(os.DirEntry) (os.FileInfo, error)) ([]LocalActivitySource, error) {
	failed := errors.New("Claude source discovery failed")
	var sources []LocalActivitySource
	seen := make(map[string]bool)
	for _, dir := range dirs {
		if ctx.Err() != nil {
			return nil, failed
		}
		root, err := os.Lstat(dir)
		if os.IsNotExist(err) && aiDiscoveryPathAbsent(dir) {
			continue // an absent configured root is unavailable, not incomplete
		}
		if err != nil {
			return nil, failed
		}
		if root.Mode()&os.ModeSymlink != 0 {
			// A dangling configured alias must not hide a source set.
			if _, err := filepath.EvalSymlinks(dir); err != nil {
				return nil, failed
			}
			root, err = os.Stat(dir)
			if err != nil {
				return nil, failed
			}
		}
		if !root.IsDir() {
			return nil, failed
		}
		base := filepath.Join(dir, "projects")
		info, err := os.Lstat(base)
		if os.IsNotExist(err) && aiDiscoveryPathAbsent(base) {
			continue // no projects root is a normal unavailable source
		}
		if err != nil {
			return nil, failed
		}
		// WalkDir does not follow a symlinked root; resolve it first.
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
			// A nested symlinked directory would otherwise hide transcripts.
			if entry.Type()&os.ModeSymlink != 0 {
				info, err := os.Stat(path)
				if err != nil {
					return err
				}
				if info.IsDir() {
					return failed
				}
			}
			if filepath.Ext(entry.Name()) != ".jsonl" {
				return nil
			}
			info, err := entryInfo(entry)
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				info, err = os.Stat(path)
				if err != nil {
					return err
				}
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
				// SourceID derives from Path; an alias visited first must not
				// create a second durable identity for the same transcript.
				sources = append(sources, LocalActivitySource{Harness: "claude", Type: "jsonl", Path: canonical})
			}
			return nil
		})
		if err != nil {
			return nil, failed // never return a partial source set or raw path
		}
	}
	return sources, nil
}

// localClaudeLine deliberately has no content, tool-result, prompt, cwd, or
// path fields. Only native event metadata enters the returned observations.
type localClaudeLine struct {
	Subtype string          `json:"subtype"`
	Tag     string          `json:"tag"`
	AgentID json.RawMessage `json:"agentId"`

	APIID      optionalModel        `json:"id"`
	RequestRef optionalModel        `json:"requestRef"`
	UUID       string               `json:"uuid"`
	ParentUUID string               `json:"parentUuid"`
	IsMeta     bool                 `json:"isMeta"`
	Sidechain  bool                 `json:"isSidechain"`
	Type       string               `json:"type"`
	Timestamp  time.Time            `json:"timestamp"`
	SessionID  *string              `json:"sessionId"`
	Usage      *localClaudeCounters `json:"usage"`
	Message    *struct {
		Model      optionalModel           `json:"model"`
		StopReason string                  `json:"stop_reason"`
		ID         string                  `json:"id"`
		Role       string                  `json:"role"`
		Content    localClaudeContentTypes `json:"content"`
		Usage      *localClaudeCounters    `json:"usage"`
	} `json:"message"`
}

type localClaudeCounters struct {
	Details struct {
		Thinking *int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`

	Input         *int64 `json:"input_tokens"`
	CacheCreation *int64 `json:"cache_creation_input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	Output        *int64 `json:"output_tokens"`
	Total         *int64 `json:"total_tokens"`
}

// Keep only block types; the JSON decoder skips text and tool-result bodies.
type localClaudeContentTypes []struct {
	Type string `json:"type"`
}

const maxClaudeTranscriptLineSize = 16 * 1024 * 1024

// Inspect only the top-level identity; discard every other value without
// building a map of the line (which would retain message bodies).
func claudeLineSessionID(line []byte) (string, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return "", false, errors.New("invalid Claude record")
	}
	var id string
	var found bool
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return "", false, errors.New("invalid Claude record")
		}
		keyName, ok := key.(string)
		if !ok {
			return "", false, errors.New("invalid Claude record")
		}
		if keyName != "sessionId" && strings.EqualFold(keyName, "sessionId") {
			return "", false, errors.New("invalid Claude session ID")
		}
		if key == "sessionId" {
			if found {
				return "", false, errors.New("duplicate Claude session ID")
			}
			found = true
			value, err := dec.Token()
			id, _ = value.(string)
			if err != nil || id == "" || len(id) > 256 || strings.ContainsRune(id, 0) {
				return "", false, errors.New("invalid Claude session ID")
			}
		} else {
			if skipClaudeJSONValue(dec) != nil {
				return "", false, errors.New("invalid Claude record")
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", false, errors.New("invalid Claude record")
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", false, errors.New("invalid Claude record")
	}
	return id, found, nil
}

func skipClaudeJSONValue(dec *json.Decoder) error {
	value, err := dec.Token()
	if err != nil {
		return err
	}
	depth := 0
	if delim, ok := value.(json.Delim); ok && (delim == '{' || delim == '[') {
		depth++
	}
	for depth > 0 {
		value, err = dec.Token()
		if err != nil {
			return err
		}
		if delim, ok := value.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

func (types *localClaudeContentTypes) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || data[0] != '[' { // plain-text and null content have no block types
		return nil
	}
	return json.Unmarshal(data, (*[]struct {
		Type string `json:"type"`
	})(types))
}

// ReadLocalClaudeSource projects only native session, role, timestamp and
// scoped usage snapshots. Message usage replaces earlier snapshots by
// (session, NativeKey); top-level usage is cumulative for the session, not a
// message delta and must not be added to message snapshots. Claude supplies no
// reliable turn boundary here.
type claudeReasoningKey struct{}

// ReadClaudeReasoningPage uses the same bounded reader and identity checks.
func ReadClaudeReasoningPage(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor) (LocalActivityRead, error) {
	return ReadLocalClaudeSource(context.WithValue(ctx, claudeReasoningKey{}, true), source, cursor)
}

func ReadLocalClaudeSource(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor) (LocalActivityRead, error) {
	reader := func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithBudgetAndLineLimit(ctx, path, cursor, onLine, defaultClockoliJSONLBudget(), maxClaudeTranscriptLineSize)
	}
	return readLocalClaudeSourceWithReader(ctx, source, cursor, reader)
}

// ReadLocalClaudeSourceVerified resumes with an authenticated prefix proof.
// Without a native seed, the session is recovered from the physical source.
func ReadLocalClaudeSourceVerified(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, proof ClockoliJSONLVerification, key []byte) (LocalActivityRead, error) {
	return ReadLocalClaudeSourceVerifiedWithSessionSeed(ctx, source, cursor, proof, key, "")
}

// ReadLocalClaudeSourceVerifiedWithSessionSeed resumes without scanning the
// committed prefix when sessionSeed is nonempty. The caller must obtain the
// native session ID from its owner-private committed map checkpoint for this
// exact cursor; never derive it from untrusted input or serialize it in the
// SHA verification checkpoint. An empty seed retains strict prefix recovery.
// The seed is used only after the proof authenticates this cursor and physical
// source version; a changed source or reset cannot inherit the seed.
func ReadLocalClaudeSourceVerifiedWithSessionSeed(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, proof ClockoliJSONLVerification, key []byte, sessionSeed string) (LocalActivityRead, error) {
	return ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(ctx, source, cursor, proof, key, sessionSeed, defaultClockoliJSONLBudget().Bytes)
}

// ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget projects at most
// maxNewBytes of new complete JSONL lines (1..32 MiB), with the existing
// 10,000-record limit. A line producing several observations is atomic. A
// nonempty sessionSeed requires the authenticated proof for this exact cursor;
// an empty seed retains strict committed-prefix reconstruction. Commit the
// returned cursor and records together, including on a partial budget stop.
func ReadLocalClaudeSourceVerifiedWithSessionSeedAndBudget(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, proof ClockoliJSONLVerification, key []byte, sessionSeed string, maxNewBytes int64) (LocalActivityRead, error) {
	return ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget(ctx, source, cursor, proof, key, sessionSeed, sessionSeed != "", maxNewBytes)
}

// ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget allows a proven
// empty lineage to resume without reconstructing an arbitrarily large prefix.
// The boolean is trusted only with the authenticated proof for this cursor.
func ReadLocalClaudeSourceVerifiedWithKnownSessionSeedAndBudget(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, proof ClockoliJSONLVerification, key []byte, sessionSeed string, seedKnown bool, maxNewBytes int64) (LocalActivityRead, error) {
	if !seedKnown && sessionSeed != "" {
		return LocalActivityRead{Partial: true}, errors.New("Claude session seed is not known")
	}
	budget := defaultClockoliJSONLBudget()
	if maxNewBytes < 1 || maxNewBytes > budget.Bytes {
		return LocalActivityRead{}, errors.New("invalid Claude read budget")
	}
	budget.Bytes = maxNewBytes
	reader := func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithProof(ctx, path, cursor, onLine, budget, maxClaudeTranscriptLineSize, proof, key)
	}
	return readLocalClaudeSourceWithReaderAndBudgetVerified(ctx, source, cursor, reader, budget, sessionSeed, seedKnown, proof, key)
}

// The injected reader makes source replacement between peek and read testable.
func readLocalClaudeSourceWithReader(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, reader func(context.Context, string, ClockoliJSONLCursor, func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error)) (LocalActivityRead, error) {
	return readLocalClaudeSourceWithReaderAndBudget(ctx, source, cursor, reader, defaultClockoliJSONLBudget())
}

func readLocalClaudeSourceWithReaderAndBudget(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, reader func(context.Context, string, ClockoliJSONLCursor, func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error), budget clockoliJSONLBudget) (LocalActivityRead, error) {
	return readLocalClaudeSourceWithReaderAndBudgetVerified(ctx, source, cursor, reader, budget, "", false, ClockoliJSONLVerification{}, nil)
}

func readLocalClaudeSourceWithReaderAndBudgetVerified(ctx context.Context, source LocalActivitySource, cursor ClockoliJSONLCursor, reader func(context.Context, string, ClockoliJSONLCursor, func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error), budget clockoliJSONLBudget, seed string, seedKnown bool, proof ClockoliJSONLVerification, key []byte) (LocalActivityRead, error) {
	var out LocalActivityRead
	if source.Harness != "claude" || source.Type != "jsonl" || source.Path == "" {
		return out, errors.New("invalid Claude source")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if seedKnown && (cursor.Offset <= 0 || proof == (ClockoliJSONLVerification{})) {
		return LocalActivityRead{Partial: true}, errors.New("Claude session seed requires a completed prefix proof")
	}
	// Without a trusted native seed, reconstruct the last explicit session
	// from the committed prefix. This O(cursor.Offset) strict fallback retains
	// its validation behavior; never persist a raw session ID in the cursor.
	fh, err := openClockoliSource(source.Path)
	if err != nil {
		return out, errors.New("open Claude source failed")
	}
	defer fh.Close() //nolint:errcheck,gosec
	prefixInfo, err := fh.Stat()
	if err != nil {
		return out, errors.New("stat Claude source failed")
	}
	var sessionID = seed
	firstID := seed
	var mixedIDs bool
	var prefixInvalid bool
	if proof != (ClockoliJSONLVerification{}) {
		if _, _, err := checkClockoliJSONLProof(fh, source.Path, prefixInfo, cursor, proof, key); err != nil {
			return LocalActivityRead{Partial: true}, err
		}
	}
	if !seedKnown && cursor.Offset > 0 && cursor.Offset <= prefixInfo.Size() {
		if _, err := fh.Seek(0, io.SeekStart); err != nil {
			return LocalActivityRead{Partial: true}, errors.New("seek Claude prefix failed")
		}
		fingerprint := sha256.New()
		bounded := io.LimitReader(fh, cursor.Offset)
		lines := bufio.NewReaderSize(bounded, 64*1024)
		var offset int64
		for offset < cursor.Offset {
			if err := ctx.Err(); err != nil {
				return LocalActivityRead{Partial: true}, err
			}
			line, lineErr := clockoliJSONLReadLineWithLimit(ctx, lines, maxClaudeTranscriptLineSize)
			if lineErr != nil {
				if errors.Is(lineErr, context.Canceled) || errors.Is(lineErr, context.DeadlineExceeded) {
					return LocalActivityRead{Partial: true}, lineErr
				}
				prefixInvalid = true
				break
			}
			offset += int64(len(line))
			_, _ = fingerprint.Write(line)
			var event localClaudeLine
			lineID, hasID, identityErr := claudeLineSessionID(line)
			if identityErr != nil || json.Unmarshal(line, &event) != nil {
				prefixInvalid = true
			} else {
				if hasID {
					if firstID != "" && lineID != firstID {
						mixedIDs = true
					}
					if firstID == "" {
						firstID = lineID
					}
					sessionID = lineID
				}
				if sessionID != "" && !event.Timestamp.IsZero() {
					if event.Usage != nil {
						_, valid := event.Usage.native()
						prefixInvalid = prefixInvalid || !valid
					}
					// The normal callback discards a contradictory message role
					// before inspecting its message-level usage. A prefix that it
					// accepted must remain resumable under the same rule.
					if event.Type == "assistant" && event.Message != nil && event.Message.Usage != nil &&
						(event.Message.Role == "" || event.Message.Role == "assistant") {
						_, valid := event.Message.Usage.native()
						prefixInvalid = prefixInvalid || !valid
					}
				}
			}
			clear(line)
		}
		// A rewritten prefix is handled by the normal reader's reset path.
		// Only a matching, fully validated prefix may seed resumed evidence.
		if offset != cursor.Offset || hex.EncodeToString(fingerprint.Sum(nil)) != cursor.PrefixSHA256 {
			sessionID = ""
			firstID, mixedIDs = "", false
			prefixInvalid = false
		}
		if prefixInvalid {
			return LocalActivityRead{Partial: true}, ErrClockoliJSONLCallback
		}
	}
	acceptedSeed := sessionID
	acceptedFirst, acceptedMixed := firstID, mixedIDs
	projectLine := func(start int64, reset bool, line []byte) (lineErr error) {
		defer func() {
			if lineErr == nil {
				acceptedSeed = sessionID
				acceptedFirst, acceptedMixed = firstID, mixedIDs
			} else {
				sessionID = acceptedSeed // rejected lines never advance lineage
				firstID, mixedIDs = acceptedFirst, acceptedMixed
			}
		}()
		if reset && start == 0 {
			sessionID = "" // stale prefix evidence cannot cross a reset
			firstID, mixedIDs = "", false
		}
		var event localClaudeLine
		lineID, hasID, identityErr := claudeLineSessionID(line)
		if identityErr != nil || json.Unmarshal(line, &event) != nil {
			return errors.New("invalid Claude record")
		}
		if hasID {
			if firstID != "" && lineID != firstID {
				mixedIDs = true
			}
			if firstID == "" {
				firstID = lineID
			}
			sessionID = lineID
		}
		if sessionID == "" || event.Timestamp.IsZero() {
			return nil
		}
		var lineRecords []LocalActivityRecord
		// A top-level usage object is a session cumulative snapshot, even on
		// lines with a message. Emit it separately so it cannot masquerade as
		// message tokens or create a fictitious turn.
		if event.Usage != nil {
			usage, valid := event.Usage.native()
			if !valid {
				return errors.New("invalid Claude usage")
			}
			lineRecords = append(lineRecords, LocalActivityRecord{
				Offset: start, SessionID: sessionID, Timestamp: event.Timestamp,
				Kind: "usage", Usage: usage,
			})
		}
		reasoning, _ := ctx.Value(claudeReasoningKey{}).(bool)
		main := hasID && !event.IsMeta && !event.Sidechain && (len(event.AgentID) == 0 || string(event.AgentID) == "null" || string(event.AgentID) == `""`)
		var role string
		var mixedUserTool bool
		switch event.Type {
		case "api-request":
			if reasoning && main && event.APIID != "" && len(event.APIID) <= 256 {
				var call struct {
					Params struct {
						Model  optionalModel `json:"model"`
						Output struct {
							Effort string `json:"effort"`
						} `json:"output_config"`
					} `json:"params"`
				}
				if json.Unmarshal(line, &call) == nil {
					lineRecords = append(lineRecords, LocalActivityRecord{Offset: start, SessionID: sessionID, Timestamp: event.Timestamp,
						Kind: "api-request", NativeKey: string(event.APIID), Model: string(call.Params.Model), Effort: call.Params.Output.Effort})
				}
			}
			if len(out.Records)+len(lineRecords) > budget.Records {
				return ErrClockoliJSONLBudget
			}
			out.Records = append(out.Records, lineRecords...)
			return nil
		case "attachment", "system":
			// Metadata can be an actual link in the main UUID chain. Keep
			// the edge only, never a prompt, tool invocation or completion.
			informational := event.Type == "system" && event.Subtype == "informational" && event.Tag == "auto_compact_window"
			if (event.Type == "attachment" || informational) && hasID && !mixedIDs && !event.IsMeta && !event.Sidechain &&
				(len(event.AgentID) == 0 || string(event.AgentID) == "null" || string(event.AgentID) == `""`) &&
				event.Message == nil && event.Usage == nil && event.UUID != "" && event.ParentUUID != "" &&
				len(event.UUID) <= 256 && len(event.ParentUUID) <= 256 && event.UUID != event.ParentUUID &&
				!strings.ContainsRune(event.UUID, 0) && !strings.ContainsRune(event.ParentUUID, 0) {
				lineRecords = append(lineRecords, LocalActivityRecord{Offset: start, SessionID: sessionID, Timestamp: event.Timestamp, Kind: "lineage", NodeID: event.UUID, TurnID: event.ParentUUID})
			}
			if len(out.Records)+len(lineRecords) > budget.Records {
				return ErrClockoliJSONLBudget
			}
			out.Records = append(out.Records, lineRecords...)
			return nil
		case "user":
			role = "user"
			if event.Message != nil {
				var text, tool bool
				for _, block := range event.Message.Content {
					switch block.Type {
					case "text":
						text = true
					case "tool_result":
						tool = true
					}
				}
				if tool {
					if text {
						mixedUserTool = true
					} else {
						role = "tool"
					}
				}
			}
		case "assistant":
			role = "assistant"
		case "tool", "tool_result":
			role = "tool"
		default:
			if len(out.Records)+len(lineRecords) > budget.Records {
				return ErrClockoliJSONLBudget
			}
			out.Records = append(out.Records, lineRecords...)
			return nil
		}
		if event.Message != nil && event.Message.Role != "" && event.Message.Role != role &&
			!(event.Type == "user" && role == "tool" && event.Message.Role == "user") {
			if len(out.Records)+len(lineRecords) > budget.Records {
				return ErrClockoliJSONLBudget
			}
			out.Records = append(out.Records, lineRecords...)
			return nil // contradictory role is not reliable evidence
		}
		record := LocalActivityRecord{
			Offset: start, SessionID: sessionID, Timestamp: event.Timestamp,
			Kind: "message", Role: role,
		}
		// Keep the parent edge through tools, including across collector pages.
		// Never traverse a fresh user instruction, metadata or sidechain.
		if !event.IsMeta && !event.Sidechain && !mixedUserTool {
			if role == "user" && len(event.UUID) <= 256 {
				record.TurnID = event.UUID
			}
			if (role == "assistant" || role == "tool") && len(event.ParentUUID) <= 256 {
				if len(event.UUID) <= 256 {
					record.NodeID = event.UUID
				}
				if role == "assistant" && event.Message != nil && (event.Message.StopReason == "end_turn" || event.Message.StopReason == "stop_sequence") {
					record.CompletedMS = event.Timestamp.UnixMilli()
				}
				record.TurnID = event.ParentUUID
			}
		}
		if role == "assistant" && event.Message != nil {
			if event.Message.ID != "" {
				record.NativeKey = event.Message.ID
				record.Model = string(event.Message.Model)
				if reasoning && main && len(event.RequestRef) <= 256 {
					record.RequestRef = string(event.RequestRef)
				}
			}
			if event.Message.Usage != nil {
				usage, valid := event.Message.Usage.native()
				if !valid {
					return errors.New("invalid Claude usage")
				}
				// Without an ID, duplicate streaming snapshots cannot be
				// reconciled. Retain role evidence but not ambiguous usage.
				if record.NativeKey != "" {
					record.Usage = usage
				}
			}
		}
		lineRecords = append(lineRecords, record)
		if mixedUserTool {
			lineRecords = append(lineRecords, LocalActivityRecord{
				Offset: start, SessionID: sessionID, Timestamp: event.Timestamp,
				Kind: "message", Role: "tool",
			})
		}
		if len(out.Records)+len(lineRecords) > budget.Records {
			return ErrClockoliJSONLBudget
		}
		out.Records = append(out.Records, lineRecords...)
		return nil
	}
	read, err := reader(ctx, source.Path, cursor, projectLine)
	// The reader verifies the committed prefix hash and opened handle; also
	// reject changes between our prefix scan and the reader's own snapshot.
	atPath, pathErr := os.Stat(source.Path)
	if pathErr != nil || !os.SameFile(prefixInfo, atPath) ||
		atPath.Size() != prefixInfo.Size() || !atPath.ModTime().Equal(prefixInfo.ModTime()) {
		return LocalActivityRead{Partial: true}, errors.New("Claude source changed during read")
	}
	out.Cursor, out.Reset, out.Partial = read.Cursor, read.Reset, read.Partial
	out.Verification = read.Verification
	if err != nil && read.Cursor == (ClockoliJSONLCursor{}) {
		out.Records = nil // source changed during read: discard unstable evidence
	}
	if read.Cursor.Offset > 0 {
		out.SessionSeed, out.SessionSeedKnown = acceptedSeed, true
		out.MixedNativeIDs = acceptedMixed
	}
	return out, err
}

func localClaudeUsage(input, creation, cached, output, total *int64) (*LocalActivityUsage, bool) {
	for _, n := range []*int64{input, creation, cached, output, total} {
		if n != nil && *n < 0 {
			return nil, false
		}
	}
	usage := &LocalActivityUsage{Semantics: "cumulative", CachedInput: cached, CacheWrite: creation, Output: output}
	// A write count alone is not a complete input count.
	if input != nil {
		n := *input
		if creation != nil {
			if *creation > math.MaxInt64-n {
				return nil, false
			}
			n += *creation
		}
		usage.Input = &n
	}
	return usage, true
}

// Thinking is a breakdown of output. Missing/inconsistent detail never
// changes the native output count or the validity of the other counters.
func (c localClaudeCounters) native() (*LocalActivityUsage, bool) {
	u, valid := localClaudeUsage(c.Input, c.CacheCreation, c.CacheRead, c.Output, c.Total)
	if n := c.Details.Thinking; valid && n != nil && c.Output != nil && *n >= 0 && *n <= *c.Output {
		u.Reasoning = n
	}
	return u, valid
}
