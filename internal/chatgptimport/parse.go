// Package chatgptimport projects the selected branch of ChatGPT exports.
// It never infers execution time or token usage from conversation timestamps.
package chatgptimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type Message struct {
	NodeID, MessageID, Role, Text string
	TimestampMS                   int64
	TimeKnown, Selected           bool
	Ordinal                       int64
	Unsupported                   int
}
type Conversation struct {
	ID, Title, CurrentNode string
	Messages               []Message
	Branches               int
	Skipped                string
}
type node struct {
	ID       string   `json:"id"`
	Parent   *string  `json:"parent"`
	Children []string `json:"children"`
	Message  *struct {
		ID     string `json:"id"`
		Author struct {
			Role string `json:"role"`
		} `json:"author"`
		CreateTime *float64 `json:"create_time"`
		Content    struct {
			Parts []json.RawMessage `json:"parts"`
		} `json:"content"`
	} `json:"message"`
}
type rawConversation struct {
	ID             string          `json:"id"`
	ConversationID string          `json:"conversation_id"`
	Title          string          `json:"title"`
	CurrentNode    *string         `json:"current_node"`
	Mapping        map[string]node `json:"mapping"`
}

var numbered = regexp.MustCompile(`^conversations(?:[-_]?\d+)?\.json$`)

// Files accepts only the conventional conversation files in an unpacked export.
func Files(path string) ([]string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().IsRegular() {
		if !strings.EqualFold(filepath.Ext(path), ".json") {
			return nil, errors.New("ChatGPT source must be JSON")
		}
		return []string{path}, nil
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("ChatGPT source must be a regular JSON file or directory")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if numbered.MatchString(e.Name()) && e.Type().IsRegular() {
			out = append(out, filepath.Join(path, e.Name()))
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, errors.New("no conversations JSON files found")
	}
	return out, nil
}

// Read streams the top-level array; only one conversation is materialized at a time.
// Malformed JSON is an error, never a successful truncated import.
func Read(path string, visit func(Conversation) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	t, err := d.Token()
	if err != nil || t != json.Delim('[') {
		return errors.New("ChatGPT export must be a JSON array")
	}
	for d.More() {
		var raw rawConversation
		if err := d.Decode(&raw); err != nil {
			return fmt.Errorf("decode conversation: %w", err)
		}
		c, err := project(raw)
		if err != nil {
			return err
		}
		if err := visit(c); err != nil {
			return err
		}
	}
	if t, err = d.Token(); err != nil || t != json.Delim(']') {
		return errors.New("incomplete ChatGPT export")
	}
	if _, err = d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing ChatGPT export data")
	}
	return nil
}

func project(raw rawConversation) (Conversation, error) {
	id := raw.ID
	if id == "" {
		id = raw.ConversationID
	}
	if id == "" || raw.ID != "" && raw.ConversationID != "" && raw.ID != raw.ConversationID || len(raw.Mapping) == 0 {
		return Conversation{}, errors.New("invalid ChatGPT conversation identity or mapping")
	}
	c := Conversation{ID: id, Title: raw.Title}
	parents := map[string]bool{}
	for key, n := range raw.Mapping {
		if n.ID != "" && n.ID != key {
			return c, fmt.Errorf("conversation %q has incompatible node ID", id)
		}
		if n.Parent != nil && *n.Parent != "" {
			if _, ok := raw.Mapping[*n.Parent]; !ok {
				return c, fmt.Errorf("conversation %q has missing parent", id)
			}
			parents[*n.Parent] = true
		}
		for _, child := range n.Children {
			other, ok := raw.Mapping[child]
			if !ok || other.Parent == nil || *other.Parent != key {
				return c, fmt.Errorf("conversation %q has incompatible child edge", id)
			}
		}
	}
	// Reject cycles even on a branch that is not currently selected.
	visited := map[string]bool{}
	for key := range raw.Mapping {
		active := map[string]bool{}
		for cursor := key; cursor != "" && !visited[cursor]; {
			if active[cursor] {
				return c, fmt.Errorf("conversation %q has parent cycle", id)
			}
			active[cursor] = true
			n := raw.Mapping[cursor]
			if n.Parent == nil {
				break
			}
			cursor = *n.Parent
		}
		for k := range active {
			visited[k] = true
		}
	}
	var leaves []string
	for _, n := range raw.Mapping {
		if len(n.Children) > 1 {
			c.Branches++
		}
	}
	for key := range raw.Mapping {
		if !parents[key] {
			leaves = append(leaves, key)
		}
	}
	if raw.CurrentNode != nil && *raw.CurrentNode != "" {
		c.CurrentNode = *raw.CurrentNode
	} else if len(leaves) == 1 {
		c.CurrentNode = leaves[0]
	} else {
		c.Skipped = "ambiguous branch without current_node"
		return c, nil
	}
	if _, ok := raw.Mapping[c.CurrentNode]; !ok {
		return c, fmt.Errorf("conversation %q has missing current_node", id)
	}
	var path []string
	seen := map[string]bool{}
	for key := c.CurrentNode; key != ""; {
		if seen[key] {
			return c, fmt.Errorf("conversation %q has parent cycle", id)
		}
		seen[key] = true
		path = append(path, key)
		n := raw.Mapping[key]
		if n.Parent == nil {
			break
		}
		key = *n.Parent
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	for i, key := range path {
		n := raw.Mapping[key]
		if n.Message == nil {
			continue
		}
		m := Message{NodeID: key, MessageID: n.Message.ID, Role: n.Message.Author.Role, Selected: true, Ordinal: int64(i)}
		if m.MessageID == "" {
			m.MessageID = key
		}
		if n.Message.CreateTime != nil {
			stamp := *n.Message.CreateTime
			if math.IsNaN(stamp) || math.IsInf(stamp, 0) || stamp < 0 || stamp > float64(time.Unix(1<<32, 0).Unix()) {
				return c, fmt.Errorf("conversation %q has invalid message timestamp", id)
			}
			m.TimestampMS = int64(math.Round(stamp * 1000))
			m.TimeKnown = true
		}
		for _, part := range n.Message.Content.Parts {
			var s string
			if json.Unmarshal(part, &s) == nil {
				if s != "" {
					if m.Text != "" {
						m.Text += "\n"
					}
					m.Text += s
				}
				continue
			}
			var o struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				ContentType string `json:"content_type"`
			}
			if json.Unmarshal(part, &o) == nil && o.Text != "" && (o.Type == "text" || o.ContentType == "text") {
				if m.Text != "" {
					m.Text += "\n"
				}
				m.Text += o.Text
			} else {
				m.Unsupported++
			}
		}
		c.Messages = append(c.Messages, m)
	}
	// Retain off-branch nodes for a later current_node change, without ever
	// presenting them as one linear inference session.
	var offBranch []string
	for key := range raw.Mapping {
		if !seen[key] {
			offBranch = append(offBranch, key)
		}
	}
	sort.Strings(offBranch)
	for _, key := range offBranch {
		n := raw.Mapping[key]
		if n.Message == nil {
			continue
		}
		m := Message{NodeID: key, MessageID: n.Message.ID, Role: n.Message.Author.Role, Ordinal: -1}
		if m.MessageID == "" {
			m.MessageID = key
		}
		if n.Message.CreateTime != nil {
			stamp := *n.Message.CreateTime
			if math.IsNaN(stamp) || math.IsInf(stamp, 0) || stamp < 0 || stamp > float64(time.Unix(1<<32, 0).Unix()) {
				return c, fmt.Errorf("conversation %q has invalid message timestamp", id)
			}
			m.TimestampMS = int64(math.Round(stamp * 1000))
			m.TimeKnown = true
		}
		for _, part := range n.Message.Content.Parts {
			var s string
			if json.Unmarshal(part, &s) == nil {
				if s != "" {
					if m.Text != "" {
						m.Text += "\n"
					}
					m.Text += s
				}
				continue
			}
			var o struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				ContentType string `json:"content_type"`
			}
			if json.Unmarshal(part, &o) == nil && o.Text != "" && (o.Type == "text" || o.ContentType == "text") {
				if m.Text != "" {
					m.Text += "\n"
				}
				m.Text += o.Text
			} else {
				m.Unsupported++
			}
		}
		c.Messages = append(c.Messages, m)
	}
	return c, nil
}
