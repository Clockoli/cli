package attributionmapping

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"strconv"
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
	result := map[string]nativeCandidate{}
	var offset int64
	line := 0
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		raw, e := r.ReadBytes('\n')
		if len(raw) == 0 && e == io.EOF {
			break
		}
		if e != nil && e != io.EOF {
			return nil, ErrUnsupported
		}
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			return nil, ErrUnsupported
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
			// lines. A missing explicit native ID cannot attest this frozen source.
			if rec.SessionID == s.NativeSessionID && (rec.Message.Role == "" || rec.Message.Role == "user") {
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
