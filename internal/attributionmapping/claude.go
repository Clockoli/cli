package attributionmapping

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributioncorpus"
)

// Claude's frozen locator is a physical line, not the message ID (which is
// absent for user records). The collector keys a user observation by the byte
// offset of that same line. Never infer a session or a turn from proximity.
func claudeCandidates(ctx context.Context, s Source, idKey, aliasKey []byte, native, sourceID string, store *activitystore.Store) (map[string]nativeCandidate, error) {
	f, err := os.Open(s.SourcePath)
	if err != nil {
		return nil, ErrUnsupported
	}
	defer f.Close()
	r := bufio.NewReader(f)
	limits := candidateLimitsFor(ctx)
	result := map[string]nativeCandidate{}
	var offset int64
	line := 0
	ownerKnown := false
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if limits.bytes == nativeCandidateByteBudget {
			limits.paged = true
		}
		if limits.paged && limits.bytes < 16<<20 {
			limits.bytes = nativeCandidateByteBudget
		}
		if limits.bytes <= 0 {
			if _, e := r.Peek(1); e == io.EOF {
				break
			}
			return nil, ErrUnsupported
		}
		raw, consumed, e := readNativeLine(ctx, r, 16<<20, limits.bytes)
		limits.bytes -= consumed
		if len(raw) == 0 && e == io.EOF {
			break
		}
		if e != nil && e != io.EOF {
			return nil, ErrUnsupported
		}
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			return nil, ErrUnsupported
		}
		// A source-map entry represents exactly one physical Claude session.
		// Inspect every accepted line, including metadata-only A→B→A lines;
		// struct unmarshaling alone hides duplicate/case-folded identity keys.
		dec := json.NewDecoder(bytes.NewReader(raw))
		if token, e := dec.Token(); e != nil || token != json.Delim('{') {
			return nil, ErrMismatch
		}
		seenID := false
		for dec.More() {
			key, e := dec.Token()
			if e != nil {
				return nil, ErrMismatch
			}
			name, ok := key.(string)
			if !ok || strings.EqualFold(name, "sessionId") && (name != "sessionId" || seenID) {
				return nil, ErrMismatch
			}
			if name == "sessionId" {
				seenID = true
				value, e := dec.Token()
				id, ok := value.(string)
				if e != nil || !ok || id == "" || len(id) > 256 || strings.ContainsRune(id, 0) || id != s.NativeSessionID {
					return nil, ErrMismatch
				}
			} else {
				var ignored json.RawMessage
				if dec.Decode(&ignored) != nil {
					return nil, ErrMismatch
				}
			}
		}
		if seenID {
			ownerKnown = true
		}
		if !ownerKnown {
			return nil, ErrMismatch
		}
		if _, e := dec.Token(); e != nil {
			return nil, ErrMismatch
		}
		if _, e := dec.Token(); e != io.EOF {
			return nil, ErrMismatch
		}
		line++
		var rec struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
			SessionID string    `json:"sessionId"`
			Message   struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &rec) != nil {
			return nil, ErrUnsupported
		}
		if rec.Type == "user" && !rec.Timestamp.IsZero() {
			// The collector discards contradictory user roles and pure tool-result
			// lines. An omitted ID inherits only the earlier verified owner.
			if ownerKnown && (rec.SessionID == "" || rec.SessionID == s.NativeSessionID) && (rec.Message.Role == "" || rec.Message.Role == "user") {
				var content string
				var blocks []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				hasText := false
				if json.Unmarshal(rec.Message.Content, &content) == nil && content != "" {
					hasText = true
				}
				if len(rec.Message.Content) > 0 && rec.Message.Content[0] == '[' {
					if json.Unmarshal(rec.Message.Content, &blocks) != nil {
						return nil, ErrUnsupported
					}
					for _, block := range blocks {
						if block.Type == "text" && block.Text != "" {
							hasText = true
						}
					}
				}
				if hasText {
					if limits.count >= maxNativeCandidates {
						return nil, ErrUnsupported
					}
					limits.count++
					event := attributioncorpus.IdentityEvent(idKey, "claude", native, "line:"+strconv.Itoa(line))
					alias := attributioncorpus.DigestAlias(aliasKey, "E", event)
					result[alias] = nativeCandidate{evidence: store.ScopedID("observation", sourceID, strconv.FormatInt(offset, 10), "message", "user")}
				}
			}
		}
		offset += int64(len(raw))
	}
	return result, nil
}
