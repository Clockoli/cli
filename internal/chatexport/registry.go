// Package chatexport registers built-in readers for exported web conversations.
// Readers normalize source data; ActivityStore owns identities and decisions.
package chatexport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Clockoli/cli/internal/chatexport/model"
	"github.com/Clockoli/cli/internal/chatgptimport"
)

type Conversation = model.Conversation
type Message = model.Message

// Capabilities describes native evidence present in one projected conversation.
// A derived identity permits stable local storage but is not a native chat ID.
type Capabilities struct {
	ConversationID bool `json:"conversation_id"`
	MessageIDs     bool `json:"message_ids"`
	Title          bool `json:"title"`
	Roles          bool `json:"roles"`
	Text           bool `json:"text"`
	Time           bool `json:"time"`
	Order          bool `json:"order"`
	Branches       bool `json:"branches"`
	NonText        bool `json:"non_text"`
}

func Inspect(format string, c Conversation) Capabilities {
	cap := Capabilities{ConversationID: c.ID != "" && format != "gemini", Title: c.Title != "", Branches: c.Branches > 0}
	if strings.HasPrefix(c.ID, "derived:") {
		cap.ConversationID = false
	}
	for _, m := range c.Messages {
		cap.MessageIDs = cap.MessageIDs || m.MessageID != "" && !strings.HasPrefix(m.MessageID, "position:") && format != "gemini"
		cap.Roles = cap.Roles || m.Role != ""
		cap.Text = cap.Text || m.Text != ""
		cap.Time = cap.Time || m.TimeKnown
		cap.Order = cap.Order || m.Ordinal >= 0
		cap.NonText = cap.NonText || m.Unsupported > 0
	}
	return cap
}

type Adapter struct {
	Name string
	Read func(string, map[string]int, func(Conversation) error) error
}

var adapters = map[string]Adapter{
	"chatgpt": {Name: "chatgpt", Read: func(path string, _ map[string]int, visit func(Conversation) error) error {
		return chatgptimport.Read(path, visit)
	}},
	"claude": {Name: "claude", Read: func(path string, _ map[string]int, visit func(Conversation) error) error {
		return readClaude(path, visit)
	}},
	"gemini": {Name: "gemini", Read: readGemini},
}

func Names() []string {
	names := make([]string, 0, len(adapters))
	for name := range adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
func Has(name string) bool { _, ok := adapters[name]; return ok }

type Selection struct {
	Format string
	Files  []string
	seen   map[string]int
}

// Discover requires one unambiguous format per import invocation. The caller
// may resolve an ambiguous archive with --format; unrelated files are ignored.
func Discover(source, forced string) (Selection, error) {
	if forced != "" {
		if _, ok := adapters[forced]; !ok {
			return Selection{}, errors.New("unknown chat export format")
		}
	}
	info, err := os.Lstat(source)
	if err != nil {
		return Selection{}, err
	}
	var paths []string
	if info.Mode().IsRegular() {
		paths = []string{source}
	} else if info.IsDir() {
		err = filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			name := strings.ToLower(entry.Name())
			if strings.HasSuffix(name, ".json") && (strings.HasPrefix(name, "conversations") || strings.HasPrefix(name, "myactivity")) || strings.HasPrefix(name, "myactivity") && strings.HasSuffix(name, ".html") {
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			return Selection{}, err
		}
	} else {
		return Selection{}, errors.New("chat export source must be a regular file or directory")
	}
	sort.Strings(paths)
	result := Selection{Format: forced, seen: map[string]int{}}
	for _, path := range paths {
		format, err := detect(path)
		if err != nil {
			return result, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if format == "" {
			if forced != "" {
				result.Files = append(result.Files, path)
			}
			continue
		}
		if forced != "" && format != forced {
			return result, fmt.Errorf("%s contains %s, expected %s", filepath.Base(path), format, forced)
		}
		if result.Format != "" && result.Format != format {
			return result, errors.New("mixed chat export formats; import each separately")
		}
		result.Format = format
		result.Files = append(result.Files, path)
	}
	if result.Format == "" || len(result.Files) == 0 {
		return result, errors.New("no supported chat export found")
	}
	return result, nil
}

func Read(selection *Selection, file string, visit func(Conversation) error) error {
	a, ok := adapters[selection.Format]
	if !ok {
		return errors.New("unknown chat export format")
	}
	return a.Read(file, selection.seen, visit)
}

func detect(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, 65536)
	n, err := f.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	b := bytes.TrimSpace(buf[:n])
	if len(b) == 0 {
		return "", errors.New("empty export")
	}
	if b[0] == '<' {
		if strings.HasPrefix(strings.ToLower(filepath.Base(path)), "myactivity") {
			return "gemini", nil
		}
		return "", nil
	}
	if b[0] != '[' && b[0] != '{' {
		return "", errors.New("invalid export content")
	}
	// Structural keys are sufficient to select a reader; the reader validates
	// the entire file before reporting a successful import.
	if bytes.Contains(b, []byte(`"mapping"`)) && bytes.Contains(b, []byte(`"current_node"`)) {
		return "chatgpt", nil
	}
	if bytes.Contains(b, []byte(`"chat_messages"`)) {
		return "claude", nil
	}
	if bytes.Contains(b, []byte(`"safeHtmlItem"`)) || bytes.Contains(b, []byte(`"Gemini Apps"`)) || strings.HasPrefix(strings.ToLower(filepath.Base(path)), "myactivity") {
		return "gemini", nil
	}
	// A valid but empty array cannot identify a service on its own.
	if json.Valid(b) && string(b) == "[]" {
		return "", nil
	}
	return "", nil
}
