package chatexport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/net/html"
)

func readGemini(path string, seen map[string]int, visit func(Conversation) error) error {
	if strings.EqualFold(filepath.Ext(path), ".html") {
		return readGeminiHTML(path, seen, visit)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	t, err := d.Token()
	if err != nil || t != json.Delim('[') {
		return errors.New("Gemini My Activity JSON must be an array")
	}
	found := 0
	for d.More() {
		var raw json.RawMessage
		if err = d.Decode(&raw); err != nil {
			return err
		}
		c, ok, err := projectGemini(raw, seen)
		if err != nil {
			return err
		}
		if ok {
			found++
			if err = visit(c); err != nil {
				return err
			}
		}
	}
	if _, err = d.Token(); err != nil {
		return err
	}
	if _, err = d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing Gemini export data")
	}
	if found == 0 {
		return errors.New("no Gemini Apps prompt records found")
	}
	return nil
}

func projectGemini(raw json.RawMessage, seen map[string]int) (Conversation, bool, error) {
	var item struct {
		ID             string            `json:"id"`
		Header         string            `json:"header"`
		Title          string            `json:"title"`
		TitleURL       string            `json:"titleUrl"`
		Time           json.RawMessage   `json:"time"`
		SafeHTML       json.RawMessage   `json:"safeHtmlItem"`
		AttachmentInfo []json.RawMessage `json:"attachmentInfo"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return Conversation{}, false, err
	}
	if item.Header != "Gemini Apps" && !strings.Contains(item.TitleURL, "gemini.google.com") {
		return Conversation{}, false, nil
	}
	user, ok := strings.CutPrefix(item.Title, "Prompted ")
	if !ok || strings.TrimSpace(user) == "" {
		return Conversation{}, false, nil
	}
	stamp, known := exportTime(item.Time)
	id := item.ID
	if id == "" {
		// My Activity may omit IDs. Time, URL and prompt identify an event
		// more strongly than text alone; an occurrence suffix preserves real
		// repeated prompts with otherwise identical metadata in one file.
		sum := sha256.Sum256([]byte(item.Header + "\x00" + item.TitleURL + "\x00" + item.Title + "\x00" + string(item.Time)))
		base := hex.EncodeToString(sum[:])
		id = fmt.Sprintf("derived:%s:%d", base, seen[base])
		seen[base]++
	}
	c := Conversation{ID: id, Title: "Gemini Apps", CurrentNode: "user"}
	c.Messages = append(c.Messages, Message{NodeID: "user", MessageID: "user", Role: "user", Text: user, TimestampMS: stamp, TimeKnown: known, Selected: true, Ordinal: 0, Unsupported: len(item.AttachmentInfo)})
	var response []string
	for _, part := range geminiHTMLParts(item.SafeHTML) {
		text := plainHTML(part)
		if text != "" {
			response = append(response, text)
		}
	}
	if len(response) > 0 {
		c.Messages = append(c.Messages, Message{NodeID: "assistant", MessageID: "assistant", Role: "assistant", Text: strings.Join(response, "\n"), Selected: true, Ordinal: 1})
		c.CurrentNode = "assistant"
	}
	return c, true, nil
}

func geminiHTMLParts(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var items []struct {
		HTML string `json:"html"`
	}
	if json.Unmarshal(raw, &items) == nil {
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.HTML)
		}
		return out
	}
	var item struct {
		HTML string `json:"html"`
	}
	if json.Unmarshal(raw, &item) == nil {
		return []string{item.HTML}
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []string{text}
	}
	return nil
}

func plainHTML(fragment string) string {
	doc, err := html.Parse(strings.NewReader(fragment))
	if err != nil {
		return ""
	}
	var parts []string
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, blocked bool) {
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style" || n.Data == "template") {
			blocked = true
		}
		if !blocked && n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" {
			parts = append(parts, strings.TrimSpace(n.Data))
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child, blocked)
		}
	}
	walk(doc, false)
	return strings.Join(parts, " ")
}

func readGeminiHTML(path string, seen map[string]int, visit func(Conversation) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	doc, err := html.Parse(f) // no script execution or external resource loading
	if err != nil {
		return err
	}
	found := 0
	var walk func(*html.Node) error
	walk = func(n *html.Node) error {
		if n.Type == html.ElementNode && hasClass(n, "outer-cell") {
			var title, when, response string
			var geminiHeader bool
			var inspect func(*html.Node)
			inspect = func(part *html.Node) {
				if part.Type == html.ElementNode && part.Data == "time" {
					for _, attr := range part.Attr {
						if attr.Key == "datetime" {
							when = attr.Val
						}
					}
				}
				if part.Type == html.ElementNode && hasClass(part, "safe-html-item") {
					response = nodeText(part)
				}
				if part.Type == html.TextNode && strings.HasPrefix(strings.TrimSpace(part.Data), "Prompted ") {
					title = strings.TrimSpace(part.Data)
				}
				if part.Type == html.TextNode && strings.TrimSpace(part.Data) == "Gemini Apps" {
					geminiHeader = true
				}
				for child := part.FirstChild; child != nil; child = child.NextSibling {
					inspect(child)
				}
			}
			inspect(n)
			if title != "" && geminiHeader {
				raw, _ := json.Marshal(map[string]any{"header": "Gemini Apps", "title": title, "time": when, "safeHtmlItem": []map[string]string{{"html": response}}})
				c, ok, err := projectGemini(raw, seen)
				if err != nil {
					return err
				}
				if ok {
					found++
					return visit(c)
				}
			}
			return nil
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(doc); err != nil {
		return err
	}
	if found == 0 {
		return errors.New("no Gemini Apps prompt records found")
	}
	return nil
}

func hasClass(n *html.Node, name string) bool {
	for _, a := range n.Attr {
		if a.Key == "class" {
			for _, part := range strings.Fields(a.Val) {
				if part == name {
					return true
				}
			}
		}
	}
	return false
}

func nodeText(n *html.Node) string {
	var parts []string
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && (node.Data == "script" || node.Data == "style") {
			return
		}
		if node.Type == html.TextNode && strings.TrimSpace(node.Data) != "" {
			parts = append(parts, strings.TrimSpace(node.Data))
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(n)
	return strings.Join(parts, " ")
}
