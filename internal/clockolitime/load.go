// Package clockolitime reads bounded, local Clockoli v1 completed time records.
// It does not persist records, access GitHub, or retain descriptions or credentials.
package clockolitime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// Match the extension's normalizeTaskTitle predicate for stored v1 records:
// only ASCII doubled spaces and CR/LF/TAB collapse inside the title. Unicode
// whitespace such as an internal NBSP is preserved, and JS slices UTF-16 units.
func validStoredWorkTitle(title string) bool {
	return strings.TrimSpace(title) == title && !strings.ContainsAny(title, "\r\n	") &&
		!strings.Contains(title, "  ") && len(utf16.Encode([]rune(title))) <= 300
}

type Entry struct {
	RecordID, ActorKind, ActorID, TaskKind, TaskID, TaskURL, Repository, UpdatedAt string
	StartMS, EndMS                                                                 int64
}
type Snapshot struct {
	Entries                   []Entry
	ActorKind, ActorID, Login string
	Complete                  bool
	RunningExcluded           int
}

const maxFile = 8 << 20
const maxTotal = 64 << 20
const maxFiles = 1024
const maxLine = 1 << 20

var loginRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
var ulidRE = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
var monthRE = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)
var dayRE = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])-([0-2][0-9]|3[01])$`)
var ownerRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
var numberRE = regexp.MustCompile(`^[1-9][0-9]*$`)

// Mirrors normalizeStoredTaskIdentity in Clockoli's src/domain/values.js.
var importedProjectRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
var importedSlugRE = regexp.MustCompile(`^[A-Za-z0-9]+(-[A-Za-z0-9]+)*$`)
var utcRE = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])-[0-3][0-9]T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]{1,3})?Z$`)
var metricRE = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$`)
var errInvalid = errors.New("invalid Clockoli time snapshot")

// Load accepts a single JSONL file as a partial scope, or a metadata-owned
// directory as a complete scope. Every failure is sanitized: no path or data.
func Load(path string, complete bool) (Snapshot, error) {
	var s Snapshot
	if path == "" {
		return s, errInvalid
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return s, errInvalid
	}
	b := &budget{}
	if complete {
		if !info.IsDir() {
			return s, errInvalid
		}
		s, err = loadDirectory(path, b)
	} else {
		if !info.Mode().IsRegular() || filepath.Ext(path) != ".jsonl" {
			return s, errInvalid
		}
		s, err = loadFile(path, "", "", b)
		if err == nil && len(s.Entries) == 0 {
			err = errInvalid
		}
	}
	if err != nil {
		return Snapshot{}, errInvalid
	}
	return s, nil
}

type budget struct {
	files int
	bytes int64
}

func (b *budget) read(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxFile || info.Size() < 0 || b.files >= maxFiles || b.bytes+info.Size() > maxTotal {
		return nil, errInvalid
	}
	// Refuse replacement/size changes between lstat and open as far as portable APIs permit.
	f, err := os.Open(path)
	if err != nil {
		return nil, errInvalid
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil || len(data) > maxFile || int64(len(data)) != info.Size() {
		return nil, errInvalid
	}
	b.files++
	b.bytes += int64(len(data))
	return data, nil
}
func object(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 || raw[0] != '{' {
		return nil, errInvalid
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, errInvalid
	}
	return m, nil
}
func required(m map[string]json.RawMessage, key string) json.RawMessage { return m[key] }
func text(m map[string]json.RawMessage, key string) (string, error) {
	var v string
	r := required(m, key)
	if len(r) == 0 || json.Unmarshal(r, &v) != nil || strings.TrimSpace(v) == "" || r[0] != '"' {
		return "", errInvalid
	}
	return v, nil
}
func timestamp(v string) (time.Time, error) {
	if !utcRE.MatchString(v) {
		return time.Time{}, errInvalid
	}
	layout := "2006-01-02T15:04:05Z"
	if dot := strings.IndexByte(v, '.'); dot >= 0 {
		layout = "2006-01-02T15:04:05." + strings.Repeat("0", len(v)-dot-2) + "Z"
	}
	t, err := time.Parse(layout, v)
	if err != nil || t.Year() < 1 || t.Format(layout) != v {
		return time.Time{}, errInvalid
	}
	return t, nil
}
func date(v string) bool {
	if !dayRE.MatchString(v) || strings.HasPrefix(v, "0000-") {
		return false
	}
	t, err := time.Parse("2006-01-02", v)
	return err == nil && t.Format("2006-01-02") == v
}
func nonEmptyFields(m map[string]json.RawMessage, fields ...string) error {
	for _, key := range fields {
		if _, err := text(m, key); err != nil {
			return errInvalid
		}
	}
	return nil
}
func taskURL(v string) (string, error) {
	if len(v) == 0 || len(v) > 2048 || strings.ContainsAny(v, "\x00\r\n	 ") {
		return "", errInvalid
	}
	parts := strings.Split(v, "/")
	if len(parts) == 3 && ownerRE.MatchString(parts[0]) && !strings.Contains(parts[0], "--") && importedProjectRE.MatchString(parts[1]) && importedSlugRE.MatchString(parts[2]) {
		// Imported identity is not a navigable URL or a GitHub repository coordinate.
		return "", nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" || u.Opaque != "" || u.String() != v || strings.HasSuffix(u.Host, ".") || strings.Contains(u.Host, "\\") || u.Hostname() != strings.ToLower(u.Hostname()) || u.Path == "" || u.Host == "github.com:443" || (u.Scheme == "https" && strings.HasSuffix(u.Host, ":443")) || (u.Scheme == "http" && strings.HasSuffix(u.Host, ":80")) {
		return "", errInvalid
	}
	if u.Hostname() == "github.com" && u.Scheme == "https" && u.Host == "github.com" {
		parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
		if len(parts) == 4 && ownerRE.MatchString(parts[0]) && !strings.Contains(parts[0], "--") && repoRE.MatchString(parts[1]) && parts[1] != "." && parts[1] != ".." && (parts[2] == "issues" || parts[2] == "pull") && numberRE.MatchString(parts[3]) {
			if _, err := strconv.ParseInt(parts[3], 10, 64); err != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.RawPath != "" {
				return "", errInvalid
			}
			return parts[0] + "/" + parts[1], nil
		}
	}
	// Nested GitHub pages can be valid generic URL tasks. They do not carry
	// a verified issue repository, and github_issue/github_pr records reject them.
	return "", nil
}
func parseRecord(line []byte, month, login, expectedState string) (Entry, error) {
	var e Entry
	m, err := object(line)
	if err != nil {
		return e, err
	}
	var version int
	if json.Unmarshal(m["schema_version"], &version) != nil || version != 1 || string(m["schema_version"]) != "1" {
		return e, errInvalid
	}
	e.RecordID, err = text(m, "id")
	if err != nil || !ulidRE.MatchString(e.RecordID) {
		return e, errInvalid
	}
	if string(m["record_type"]) != `"work"` {
		return e, errInvalid
	}
	actor, err := object(m["actor"])
	if err != nil {
		return e, err
	}
	if err = nonEmptyFields(actor, "kind", "id", "name"); err != nil {
		return e, err
	}
	e.ActorKind, _ = text(actor, "kind")
	e.ActorID, _ = text(actor, "id")
	name, _ := text(actor, "name")
	if login != "" && name != login {
		return e, errInvalid
	}
	item, err := object(m["work_item"])
	if err != nil {
		return e, err
	}
	if err = nonEmptyFields(item, "kind", "id"); err != nil {
		return e, err
	}
	e.TaskKind, _ = text(item, "kind")
	e.TaskID, _ = text(item, "id")
	e.TaskURL, err = text(item, "url")
	if err != nil {
		return e, err
	}
	e.Repository, err = taskURL(e.TaskURL)
	if err != nil {
		return e, err
	}
	if e.TaskKind == "github_issue" || e.TaskKind == "github_pr" {
		route := "/issues/"
		if e.TaskKind == "github_pr" {
			route = "/pull/"
		}
		if e.Repository == "" || !strings.Contains(e.TaskURL, route) {
			return e, errInvalid
		}
	}
	var title string
	if json.Unmarshal(item["title"], &title) != nil || len(item["title"]) == 0 || item["title"][0] != '"' || !validStoredWorkTitle(title) {
		return e, errInvalid
	}
	activity, err := object(m["activity"])
	if err != nil {
		return e, err
	}
	if string(activity["state"]) != `"`+expectedState+`"` {
		return e, errInvalid
	}
	startStr, err := text(activity, "started_at")
	if err != nil {
		return e, err
	}
	start, err := timestamp(startStr)
	if err != nil {
		return e, err
	}
	e.StartMS = start.UnixMilli()
	if expectedState == "running" {
		if string(activity["ended_at"]) != "null" {
			return e, errInvalid
		}
	} else {
		endStr, err := text(activity, "ended_at")
		if err != nil {
			return e, err
		}
		end, err := timestamp(endStr)
		if err != nil || end.Before(start) {
			return e, errInvalid
		}
		e.EndMS = end.UnixMilli()
	}
	localDate, err := text(activity, "local_date")
	if err != nil || !date(localDate) || (month != "" && !strings.HasPrefix(localDate, month+"-")) {
		return e, errInvalid
	}
	zone, err := text(activity, "timezone")
	if err != nil {
		return e, err
	}
	if zone == "Local" || strings.Contains(zone, "..") || strings.HasPrefix(zone, "/") {
		return e, errInvalid
	}
	if _, err = time.LoadLocation(zone); err != nil {
		return e, errInvalid
	}
	producer, err := object(m["producer"])
	if err != nil {
		return e, err
	}
	if err = nonEmptyFields(producer, "kind", "name", "version"); err != nil {
		return e, err
	}
	var description string
	if json.Unmarshal(m["description"], &description) != nil || len(m["description"]) == 0 || m["description"][0] != '"' || len(utf16.Encode([]rune(description))) > 2000 {
		return e, errInvalid
	}
	metadata, err := object(m["metadata"])
	if err != nil {
		return e, err
	}
	if b, ok := metadata["billable"]; ok && string(b) != "true" && string(b) != "false" {
		return e, errInvalid
	}
	metrics, err := object(m["metrics"])
	if err != nil {
		return e, err
	}
	for name, raw := range metrics {
		if !metricRE.MatchString(name) {
			return e, errInvalid
		}
		v, err := object(raw)
		if err != nil {
			return e, err
		}
		if err = nonEmptyFields(v, "unit", "aggregation", "source"); err != nil {
			return e, err
		}
		if len(v["value"]) == 0 || (v["value"][0] != '"' && v["value"][0] != '-' && (v["value"][0] < '0' || v["value"][0] > '9')) {
			return e, errInvalid
		}
		a, _ := text(v, "aggregation")
		if a != "sum" && a != "max" && a != "min" && a != "last" && a != "none" {
			return e, errInvalid
		}
	}
	if raw, ok := m["execution"]; ok {
		x, err := object(raw)
		if err != nil {
			return e, err
		}
		if err = nonEmptyFields(x, "id"); err != nil {
			return e, err
		}
		if a, ok := x["attempt"]; ok {
			var n int
			if json.Unmarshal(a, &n) != nil || n <= 0 {
				return e, errInvalid
			}
		}
	}
	createdStr, err := text(m, "created_at")
	if err != nil {
		return e, err
	}
	e.UpdatedAt, err = text(m, "updated_at")
	if err != nil {
		return e, err
	}
	created, err := timestamp(createdStr)
	if err != nil {
		return e, err
	}
	updated, err := timestamp(e.UpdatedAt)
	if err != nil || updated.Before(created) {
		return e, errInvalid
	}
	return e, nil
}
func loadFile(path, month, login string, b *budget) (Snapshot, error) {
	s := Snapshot{Entries: []Entry{}, Login: login}
	data, err := b.read(path)
	if err != nil {
		return s, err
	}
	if len(data) == 0 {
		return s, nil
	}
	if data[len(data)-1] != '\n' {
		return s, errInvalid
	}
	lines := bytes.Split(data[:len(data)-1], []byte{'\n'})
	seen := make(map[string]bool)
	for _, line := range lines {
		if len(line) == 0 || len(line) > maxLine || len(bytes.TrimSpace(line)) == 0 {
			return s, errInvalid
		}
		e, err := parseRecord(line, month, login, "completed")
		if err != nil || seen[e.RecordID] {
			return s, errInvalid
		}
		seen[e.RecordID] = true
		if s.ActorID != "" && (s.ActorKind != e.ActorKind || s.ActorID != e.ActorID || s.Login != eLogin(line)) {
			return s, errInvalid
		}
		s.ActorKind = e.ActorKind
		s.ActorID = e.ActorID
		if s.Login == "" {
			s.Login = eLogin(line)
		}
		s.Entries = append(s.Entries, e)
	}
	return s, nil
}
func eLogin(line []byte) string {
	m, _ := object(line)
	a, _ := object(m["actor"])
	v, _ := text(a, "name")
	return v
}
func loadDirectory(root string, b *budget) (Snapshot, error) {
	s := Snapshot{Entries: []Entry{}, Complete: true}
	metaPath := filepath.Join(root, ".clockoli")
	if !isDir(metaPath) {
		return s, errInvalid
	}
	raw, err := b.read(filepath.Join(metaPath, "user.json"))
	if err != nil {
		return s, err
	}
	m, err := object(raw)
	if err != nil || len(m) != 3 || string(m["version"]) != "1" {
		return s, errInvalid
	}
	var userID int64
	if json.Unmarshal(m["githubUserId"], &userID) != nil || userID <= 0 || userID > 9007199254740991 {
		return s, errInvalid
	}
	s.Login, err = text(m, "storageLogin")
	if err != nil || !loginRE.MatchString(s.Login) {
		return s, errInvalid
	}
	s.ActorKind = "human"
	s.ActorID = fmt.Sprintf("github:%d", userID)
	activePath := filepath.Join(root, "active")
	if _, err := os.Lstat(activePath); err == nil {
		if !isDir(activePath) {
			return s, errInvalid
		}
		// The initialized personal branch may retain an empty scaffold file
		// alongside its one running timer.
		files, err := readDirBounded(activePath, 2)
		if err != nil {
			return s, errInvalid
		}
		for _, file := range files {
			if file.Name() == ".gitkeep" && file.Type().IsRegular() {
				placeholder, err := b.read(filepath.Join(activePath, file.Name()))
				if err != nil || len(placeholder) != 0 {
					return s, errInvalid
				}
				continue
			}
			if file.Name() != s.Login+".json" || !file.Type().IsRegular() {
				return s, errInvalid
			}
			raw, err := b.read(filepath.Join(activePath, file.Name()))
			if err != nil || len(raw) < 2 || raw[len(raw)-2] != '}' || raw[len(raw)-1] != '\n' {
				return s, errInvalid
			}
			record, err := parseRecord(raw[:len(raw)-1], "", s.Login, "running")
			if err != nil || record.ActorKind != s.ActorKind || record.ActorID != s.ActorID {
				return s, errInvalid
			}
			s.RunningExcluded++
		}
	} else if !os.IsNotExist(err) {
		return s, errInvalid
	}
	// A complete scope requires the mandatory projection, even when empty.
	raw, err = b.read(filepath.Join(metaPath, "tasks.json"))
	if err != nil {
		return s, err
	}
	index, err := validateIndex(raw, s.Login)
	if err != nil {
		return s, err
	}
	timesPath := filepath.Join(root, "times")
	if _, err := os.Lstat(timesPath); os.IsNotExist(err) {
		return s, compareIndex(index, s.Entries)
	} else if err != nil || !isDir(timesPath) {
		return s, errInvalid
	}
	months, err := readDirBounded(timesPath, maxFiles+1)
	if err != nil {
		return s, errInvalid
	}
	ids := make(map[string]bool)
	for _, month := range months {
		if month.Name() == ".gitkeep" && month.Type().IsRegular() {
			placeholder, err := b.read(filepath.Join(timesPath, month.Name()))
			if err != nil || len(placeholder) != 0 {
				return s, errInvalid
			}
			continue
		}
		if !monthRE.MatchString(month.Name()) || !month.IsDir() || month.Type()&os.ModeSymlink != 0 {
			return s, errInvalid
		}
		dir := filepath.Join(timesPath, month.Name())
		files, err := readDirBounded(dir, maxFiles)
		if err != nil {
			return s, errInvalid
		}
		for _, file := range files {
			if file.Name() != s.Login+".jsonl" || !file.Type().IsRegular() {
				return s, errInvalid
			}
			piece, err := loadFile(filepath.Join(dir, file.Name()), month.Name(), s.Login, b)
			if err != nil {
				return s, err
			}
			for _, e := range piece.Entries {
				if ids[e.RecordID] || e.ActorKind != s.ActorKind || e.ActorID != s.ActorID {
					return s, errInvalid
				}
				ids[e.RecordID] = true
				s.Entries = append(s.Entries, e)
			}
		}
	}
	return s, compareIndex(index, s.Entries)
}
func readDirBounded(path string, limit int) ([]os.DirEntry, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, errInvalid
	}
	defer dir.Close()
	entries, err := dir.ReadDir(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > limit {
		return nil, errInvalid
	}
	return entries, nil
}
func isDir(path string) bool {
	i, err := os.Lstat(path)
	return err == nil && i.IsDir() && i.Mode()&os.ModeSymlink == 0
}

type indexSummary struct {
	seconds int64
	ids     []string
}

func validateIndex(raw []byte, login string) (map[string]indexSummary, error) {
	m, err := object(raw)
	if err != nil || len(m) != 3 || string(m["version"]) != "1" {
		return nil, errInvalid
	}
	v, err := text(m, "storageLogin")
	if err != nil || v != login {
		return nil, errInvalid
	}
	tasks, err := object(m["tasks"])
	if err != nil {
		return nil, err
	}
	projection := make(map[string]indexSummary, len(tasks))
	known := make(map[string]bool)
	for identity, raw := range tasks {
		if _, err = taskURL(identity); err != nil {
			return nil, err
		}
		summary, err := object(raw)
		if err != nil {
			return nil, err
		}
		var seconds, session int64
		if json.Unmarshal(summary["totalSeconds"], &seconds) != nil || seconds < 0 || seconds > 9007199254740991 || json.Unmarshal(summary["sessionCount"], &session) != nil || session <= 0 {
			return nil, errInvalid
		}
		var ids []string
		if json.Unmarshal(summary["recordIds"], &ids) != nil || int64(len(ids)) != session {
			return nil, errInvalid
		}
		for i, id := range ids {
			if !ulidRE.MatchString(id) || i > 0 && ids[i-1] >= id || known[id] {
				return nil, errInvalid
			}
			known[id] = true
		}
		projection[identity] = indexSummary{seconds, ids}
	}
	return projection, nil
}

// compareIndex treats only completed monthly records as the authoritative projection.
// The active timer may share an ID with a completed record during Stop recovery.
func compareIndex(index map[string]indexSummary, entries []Entry) error {
	actual := make(map[string]indexSummary)
	for _, entry := range entries {
		summary := actual[entry.TaskURL]
		seconds := (entry.EndMS - entry.StartMS) / 1000
		if seconds < 0 || summary.seconds > 9007199254740991-seconds {
			return errInvalid
		}
		summary.seconds += seconds
		summary.ids = append(summary.ids, entry.RecordID)
		actual[entry.TaskURL] = summary
	}
	if len(actual) != len(index) {
		return errInvalid
	}
	for identity, got := range actual {
		want, exists := index[identity]
		if !exists || want.seconds != got.seconds || len(want.ids) != len(got.ids) {
			return errInvalid
		}
		sort.Strings(got.ids)
		for i, id := range got.ids {
			if want.ids[i] != id {
				return errInvalid
			}
		}
	}
	return nil
}
