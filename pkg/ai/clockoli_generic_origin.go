package ai

import (
	"bufio"
	"bytes"
	"crypto/md5" // Native Kimi folder convention only. Never an authenticity check.
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type InputOrigin string

const (
	UnknownInput   InputOrigin = "unknown"
	DirectInput    InputOrigin = "corroborated"
	ProbableInput  InputOrigin = "probable"
	GeneratedInput InputOrigin = "generated"
	ChildInput     InputOrigin = "child"
	ServiceInput   InputOrigin = "service"
)

// Grants require an explicit local authorization. No ambient homes,
// arbitrary database paths or parser aliases are accepted.
type GenericGrant struct {
	Files    []string `json:"files,omitempty"`
	Provider string   `json:"provider"`
	Root     string   `json:"root"`
	Project  string   `json:"project"`
}
type GenericSource struct {
	path, provider, format, repository, parent, dependency string
	history                                                map[[32]byte]int
}

func (g GenericSource) Location() (string, string, string) { return g.provider, g.format, g.path }
func (g GenericSource) Repository() string                 { return g.repository }
func (g GenericSource) Dependency() string                 { return g.dependency }

func canonicalNative(path string, dir bool) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	st, e := os.Lstat(path)
	return err == nil && real == path && e == nil && ((dir && st.IsDir()) || (!dir && st.Mode().IsRegular() && singleGenericLink(path, st)))
}
func nativeSmall(path string, limit int64) ([]byte, error) {
	if !canonicalNative(path, false) {
		return nil, errGenericObservation
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, errGenericObservation
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, errGenericObservation
	}
	return b, nil
}

var nativeRemote = regexp.MustCompile(`^(https://github\.com/|git@github\.com:|ssh://git@github\.com/)([a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+)$`)

func projectRepository(project string) (string, error) {
	cfg, e := nativeSmall(filepath.Join(project, ".git", "config"), 256<<10)
	if e != nil {
		return "", e
	}
	var repo string
	origin := false
	for _, line := range strings.Split(string(cfg), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			origin = line == `[remote "origin"]`
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !origin || !ok || strings.TrimSpace(k) != "url" {
			continue
		}
		parts := nativeRemote.FindStringSubmatch(strings.TrimSuffix(strings.TrimSpace(v), ".git"))
		if len(parts) != 3 || repo != "" {
			return "", errGenericObservation
		}
		repo = strings.ToLower(parts[2])
	}
	if repo == "" {
		return "", errGenericObservation
	}
	return repo, nil
}

func DiscoverGeneric(g GenericGrant) ([]GenericSource, error) {
	if _, e := selectedProfile(g.Provider); e != nil || !canonicalNative(g.Root, true) || !canonicalNative(g.Project, true) {
		return nil, errGenericObservation
	}
	repo, e := projectRepository(g.Project)
	if e != nil {
		return nil, e
	}
	src := GenericSource{provider: g.Provider, repository: repo}
	var out []GenericSource
	add := func(path, format, parent string) error {
		if !canonicalNative(path, false) || len(out) >= 512 {
			return errGenericObservation
		}
		a := src
		a.path, a.format, a.parent = path, format, parent
		a.dependency = fmt.Sprintf("%x", sha256.Sum256([]byte(repo+"\x00"+g.Project+"\x00"+parent+"\x00"+src.dependency)))
		out = append(out, a)
		return nil
	}
	if (g.Provider == "kimi" || g.Provider == "kilocode" || g.Provider == "crush") && len(g.Files) > 0 {
		return nil, errGenericObservation
	}
	switch g.Provider {
	case "kimi":
		raw, e := nativeSmall(filepath.Join(g.Root, "kimi.json"), 2<<20)
		var meta struct {
			Work []struct{ Path, Kaos string } `json:"work_dirs"`
		}
		if e != nil || json.Unmarshal(raw, &meta) != nil {
			return nil, errGenericObservation
		}
		matched := false
		for _, v := range meta.Work {
			if v.Path == g.Project && (v.Kaos == "" || v.Kaos == "local") {
				matched = true
			}
		}
		if !matched {
			return nil, errGenericObservation
		}
		key := fmt.Sprintf("%x", md5.Sum([]byte(g.Project)))
		hpath := filepath.Join(g.Root, "user-history", key+".jsonl")
		if _, err := os.Lstat(hpath); !errors.Is(err, os.ErrNotExist) {
			b, e := nativeSmall(hpath, 8<<20)
			if e != nil {
				return nil, e
			}
			src.dependency = fmt.Sprintf("%x", sha256.Sum256(b))
			src.history = map[[32]byte]int{}
			scanner := bufio.NewScanner(bytes.NewReader(b))
			scanner.Buffer(nil, 256<<10)
			for scanner.Scan() {
				var h struct{ Content string }
				if json.Unmarshal(scanner.Bytes(), &h) != nil || len(src.history) >= 50000 {
					return nil, errGenericObservation
				}
				src.history[sha256.Sum256([]byte(strings.TrimSpace(h.Content)))]++
			}
			if scanner.Err() != nil {
				return nil, errGenericObservation
			}
		}
		dir := filepath.Join(g.Root, "sessions", key)
		if !canonicalNative(dir, true) {
			return nil, errGenericObservation
		}
		f, e := os.Open(dir)
		if e != nil {
			return nil, errGenericObservation
		}
		defer f.Close()
		entries, e := f.ReadDir(513)
		if (e != nil && e != io.EOF) || len(entries) > 512 {
			return nil, errGenericObservation
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				return nil, errGenericObservation
			}
			if !entry.IsDir() {
				continue
			}
			path := filepath.Join(dir, entry.Name(), "wire.jsonl")
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				continue
			}
			if e := add(path, "jsonl", ""); e != nil {
				return nil, e
			}
		}
	case "kilocode":
		// A private export of the extension's global taskHistory, not its API body.
		b, e := nativeSmall(filepath.Join(g.Root, "globalState.json"), 8<<20)
		var x struct {
			TaskHistory []struct{ ID, Workspace, RootTaskID, ParentTaskID string }
		}
		if e != nil || json.Unmarshal(b, &x) != nil || x.TaskHistory == nil {
			return nil, errGenericObservation
		}
		seen := map[string]bool{}
		for _, v := range x.TaskHistory {
			if seen[v.ID] || !filepath.IsLocal(v.ID) || filepath.Base(v.ID) != v.ID || v.ID == "." {
				return nil, errGenericObservation
			}
			seen[v.ID] = true
			if v.Workspace != g.Project {
				continue
			}
			parent := v.ParentTaskID
			if parent == "" && v.RootTaskID != v.ID {
				parent = v.RootTaskID
			}
			if e := add(filepath.Join(g.Root, "tasks", v.ID, "ui_messages.json"), "json", parent); e != nil {
				return nil, e
			}
		}
	case "crush":
		if g.Root != filepath.Join(g.Project, ".crush") {
			return nil, errGenericObservation
		}
		if e := add(filepath.Join(g.Root, "crush.db"), "sqlite", ""); e != nil {
			return nil, e
		}
	default:
		if len(g.Files) == 0 || len(g.Files) > 512 {
			return nil, errGenericObservation
		}
		profile, _ := selectedProfile(g.Provider)
		for _, rel := range g.Files {
			if !filepath.IsLocal(rel) || filepath.Clean(rel) != rel || strings.Contains(rel, ":") {
				return nil, errGenericObservation
			}
			path := filepath.Join(g.Root, rel)
			format := profile.formatFor(path)
			if format == "" || !canonicalNative(filepath.Dir(path), true) {
				return nil, errGenericObservation
			}
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				continue
			}
			if e := add(path, format, ""); e != nil {
				return nil, e
			}
		}
	}
	return out, nil
}

// This is evidence of an interactive channel, not proof of the operator's
// physical identity. Never promote role alone or assume a channel is immutable.
func (g GenericSource) classify(rows []GenericEvent) error {
	sessions := map[string]bool{}
	channels := map[string]string{}
	for _, r := range rows {
		if r.Table == "sessions" {
			sessions[r.Session] = true
			channels[r.Session] = r.Channel
		}
	}
	for i := range rows {
		r := &rows[i]
		if g.parent != "" {
			r.Child = true
			r.Parent = g.parent
		}
		if g.provider == "crush" && r.Table == "messages" && !sessions[r.Session] {
			return errGenericObservation
		}
		// Kimi writes this replay marker as a complete wire turn even
		// when the import itself involved no model request.
		if g.provider == "kimi" && r.Begin && strings.HasPrefix(r.Text, "[Imported context from ") && strings.HasSuffix(r.Text, "]") {
			r.Generated = true
		}
		origin := UnknownInput
		switch {
		case r.Child:
			origin = ChildInput
		case r.Generated || r.Hidden:
			origin = GeneratedInput
		case r.Service || r.Table == "messages" && channels[r.Session] != "":
			origin = ServiceInput
		case r.Text != "" && !r.Invalid && !r.At.IsZero():
			origin = ProbableInput
			if g.provider == "kimi" && r.Begin && g.history[sha256.Sum256([]byte(r.Text))] == 1 {
				origin = DirectInput
			}
			if g.provider == "kilocode" && r.Kind == "user_feedback" && r.Facts["response"] == "resume" {
				origin = DirectInput
			}
		}
		if origin == ChildInput || origin == GeneratedInput || origin == ServiceInput {
			r.Text = ""
		}
		r.Facts["human"] = string(origin)
	}
	return nil
}
