package chatexport

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Claude's account export and Desktop export use the same web conversation
// domain. This reader deliberately does not inspect local Claude Code JSONL.
func readClaude(path string, visit func(Conversation) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	t, err := d.Token()
	if err != nil {
		return err
	}
	visitRaw := func(raw json.RawMessage) error {
		c, err := projectClaude(raw)
		if err != nil {
			return err
		}
		return visit(c)
	}
	switch t {
	case json.Delim('['):
		for d.More() {
			var raw json.RawMessage
			if err = d.Decode(&raw); err != nil {
				return err
			}
			if err = visitRaw(raw); err != nil {
				return err
			}
		}
		if _, err = d.Token(); err != nil {
			return err
		}
	case json.Delim('{'):
		var fields = map[string]json.RawMessage{}
		for d.More() {
			key, e := d.Token()
			if e != nil {
				return e
			}
			var value json.RawMessage
			if e = d.Decode(&value); e != nil {
				return e
			}
			fields[key.(string)] = value
		}
		if _, err = d.Token(); err != nil {
			return err
		}
		if raw, ok := fields["conversations"]; ok {
			var items []json.RawMessage
			if err = json.Unmarshal(raw, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err = visitRaw(item); err != nil {
					return err
				}
			}
		} else {
			raw, _ := json.Marshal(fields)
			if err = visitRaw(raw); err != nil {
				return err
			}
		}
	default:
		return errors.New("Claude export must be conversations JSON")
	}
	if _, err = d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing Claude export data")
	}
	return nil
}

func projectClaude(raw json.RawMessage) (Conversation, error) {
	var item struct {
		UUID         string            `json:"uuid"`
		ID           string            `json:"id"`
		Name         string            `json:"name"`
		Title        string            `json:"title"`
		ChatMessages []json.RawMessage `json:"chat_messages"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return Conversation{}, err
	}
	id := item.UUID
	if id == "" {
		id = item.ID
	}
	if id == "" {
		return Conversation{}, errors.New("Claude conversation has no native ID")
	}
	c := Conversation{ID: id, Title: item.Name}
	if c.Title == "" {
		c.Title = item.Title
	}
	if item.ChatMessages == nil {
		return c, fmt.Errorf("Claude conversation %q has no chat_messages", id)
	}
	parents := make([]string, 0, len(item.ChatMessages))
	indices := make(map[string]int, len(item.ChatMessages))
	for i, rawMessage := range item.ChatMessages {
		var m struct {
			UUID        string            `json:"uuid"`
			ID          string            `json:"id"`
			Sender      string            `json:"sender"`
			Role        string            `json:"role"`
			Text        string            `json:"text"`
			Content     json.RawMessage   `json:"content"`
			CreatedAt   json.RawMessage   `json:"created_at"`
			Parent      string            `json:"parent_message_uuid"`
			Attachments []json.RawMessage `json:"attachments"`
			Files       []json.RawMessage `json:"files"`
		}
		if err := json.Unmarshal(rawMessage, &m); err != nil {
			return c, err
		}
		id := m.UUID
		if id == "" {
			id = m.ID
		}
		if id == "" {
			id = fmt.Sprintf("position:%d", i)
		}
		if _, exists := indices[id]; exists {
			c.Skipped = "duplicate Claude message identity"
			return c, nil
		}
		indices[id] = i
		parents = append(parents, m.Parent)
		role := m.Sender
		if role == "" {
			role = m.Role
		}
		if role == "human" {
			role = "user"
		}
		if role == "ai" {
			role = "assistant"
		}
		if role == "" {
			role = "unknown"
		}
		body, unsupported := claudeText(m.Content)
		if body == "" {
			body = m.Text
		}
		stamp, known := exportTime(m.CreatedAt)
		c.Messages = append(c.Messages, Message{NodeID: id, MessageID: id, Role: role, Text: body, TimestampMS: stamp, TimeKnown: known, Ordinal: int64(i), Unsupported: unsupported + claudeAttachmentCount(m.Attachments, m.Files)})
	}
	if len(c.Messages) == 0 {
		return c, nil
	}
	hasParent := false
	for _, parent := range parents {
		if parent != "" && strings.Trim(strings.ReplaceAll(parent, "-", ""), "0") != "" {
			hasParent = true
			break
		}
	}
	if !hasParent {
		for i := range c.Messages {
			c.Messages[i].Selected = true
		}
		c.CurrentNode = c.Messages[len(c.Messages)-1].MessageID
		return c, nil
	}
	children := make([]int, len(c.Messages))
	for i, parent := range parents {
		if parent == "" || strings.Trim(strings.ReplaceAll(parent, "-", ""), "0") == "" {
			continue
		}
		j, exists := indices[parent]
		if i == 0 && !exists {
			continue // Native root marker is outside the exported messages.
		}
		if !exists || j >= i {
			c.Skipped = "unverified Claude message parent relationship"
			return c, nil
		}
		children[j]++
	}
	var leaves, assistantLeaves []int
	for i, count := range children {
		if count == 0 {
			leaves = append(leaves, i)
			if c.Messages[i].Role == "assistant" {
				assistantLeaves = append(assistantLeaves, i)
			}
		}
	}
	selected := -1
	switch {
	case len(leaves) == 1:
		selected = leaves[0]
	case len(assistantLeaves) == 1:
		// A sole completed assistant branch gives a verified continuation.
		selected = assistantLeaves[0]
	default:
		c.Skipped = "ambiguous Claude conversation branches"
		return c, nil
	}
	c.CurrentNode = c.Messages[selected].MessageID
	c.Branches = len(leaves) - 1
	for selected >= 0 {
		c.Messages[selected].Selected = true
		parent := parents[selected]
		if parent == "" || strings.Trim(strings.ReplaceAll(parent, "-", ""), "0") == "" {
			break
		}
		prior, exists := indices[parent]
		if !exists {
			break
		}
		selected = prior
	}
	return c, nil
}

func claudeAttachmentCount(attachments, files []json.RawMessage) int {
	seen := map[string]bool{}
	count := 0
	for _, raw := range append(append([]json.RawMessage(nil), attachments...), files...) {
		var item struct {
			Name string `json:"file_name"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Name != "" {
			if seen[item.Name] {
				continue
			}
			seen[item.Name] = true
		}
		count++
	}
	return count
}

func claudeText(raw json.RawMessage) (string, int) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", 0
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value, 0
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return "", 1
	}
	var parts []string
	unsupported := 0
	for _, rawBlock := range blocks {
		var text string
		if json.Unmarshal(rawBlock, &text) == nil {
			if text != "" {
				parts = append(parts, text)
			}
			continue
		}
		var block struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(rawBlock, &block) == nil && (block.Type == "text" || block.Type == "") && block.Text != "" {
			parts = append(parts, block.Text)
		} else {
			unsupported++
		}
	}
	return strings.Join(parts, "\n"), unsupported
}

func exportTime(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, value); err == nil {
				return t.UnixMilli(), true
			}
		}
		return 0, false
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		if n, err := number.Int64(); err == nil && n > 0 {
			if n < 100000000000 {
				return n * 1000, true
			}
			return n, true
		}
	}
	return 0, false
}
