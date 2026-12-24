// Package clockolitime reads an explicitly authorized local Clockoli v1 export.
// It projects completed work into inert values; it never writes or discovers repositories.
package clockolitime

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
)

type Completeness string

const (
	Partial  Completeness = "partial"
	Complete Completeness = "complete"
)

type Record struct {
	KnownMS                                              int64  `json:"-"`
	WorkDescription                                      string `json:"-"`
	ID, ActorKind, ActorID, TaskKind, TaskID, URL, Title string
	Description                                          string `json:"-"` // Local matching context only; never exported.
	StartUTC, EndUTC                                     time.Time
	running                                              bool
}

func (r Record) IsRunning() bool { return r.running }

type AttributionSnapshot struct {
	Completeness Completeness
	Records      []Record
	// Set only after the transport has verified both sides of a live timer.
	// Never contributes an interval to Records or to time reconciliation.
	pinned *Record
}

const (
	maxRecordBytes     = 1 << 20
	maxSnapshotBytes   = 32 << 20
	maxSnapshotRecords = 50000
	maxIndexBytes      = 32 << 20
)

var ErrSnapshotLimit = errors.New("snapshot read limit exceeded")

// snapshotBeforeOpen is a deterministic test seam between validation and open.
// It is nil in production and tests must not use it concurrently.
var snapshotBeforeOpen func(string)

// snapshotAfterRead is a deterministic test seam before revision verification.
var snapshotAfterRead func(string)

type snapshotFile struct {
	parent *os.Root
	name   string
	digest [32]byte
	limit  int64
}
type snapshotDirectory struct {
	root    *os.Root
	path    string
	entries []string
}

func entryNames(entries []os.DirEntry) []string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name() + ":" + entry.Type().String()
	}
	return names
}

// Re-read content through pinned roots: in-place rewrites can preserve size and
// timestamps, while renamed replacements must not be silently followed.
func verifySnapshot(abs string, files []snapshotFile, dirs []snapshotDirectory) error {
	current, err := authorizedRoot(abs)
	if err != nil {
		return errors.New("snapshot directory changed")
	}
	defer current.Close()
	before, err := dirs[0].root.Stat(".")
	after, afterErr := current.Stat(".")
	if err != nil || afterErr != nil || !os.SameFile(before, after) {
		return errors.New("snapshot directory changed")
	}
	for _, dir := range dirs {
		opened, openErr := current.OpenRoot(dir.path)
		if openErr != nil {
			return errors.New("snapshot directory changed")
		}
		expected, statErr := dir.root.Stat(".")
		actual, actualErr := opened.Stat(".")
		opened.Close()
		if statErr != nil || actualErr != nil || !os.SameFile(expected, actual) {
			return errors.New("snapshot directory changed")
		}
		entries, err := rootEntries(dir.root)
		if err != nil || !reflect.DeepEqual(entryNames(entries), dir.entries) {
			return errors.New("snapshot directory changed")
		}
	}
	for _, f := range files {
		file, err := checkedFile(f.parent, f.name, "")
		if err != nil {
			return errors.New("snapshot file changed")
		}
		h := sha256.New()
		n, readErr := io.Copy(h, io.LimitReader(file, f.limit+1))
		closeErr := file.Close()
		if readErr != nil || closeErr != nil || n > f.limit || !bytes.Equal(h.Sum(nil), f.digest[:]) {
			return errors.New("snapshot file changed")
		}
	}
	return nil
}

func safeIO(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("snapshot entry missing")
	}
	return errors.New("snapshot I/O failure")
}

var (
	attributionLoginRE  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	attributionMonthRE  = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)
	idRE                = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
	dateRE              = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$`)
	attributionUTCRE    = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])-([0-2][0-9]|3[01])T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]{1,3})?Z$`)
	attributionMetricRE = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$`)
	bareRE              = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9][A-Za-z0-9._-]*)/([A-Za-z0-9]+(-[A-Za-z0-9]+)*)$`)
	githubRE            = regexp.MustCompile(`^/[^/]+/[^/]+/(issues|pull)/[1-9][0-9]*/?$`)
)

func obj(v any) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("expected object")
	}
	return m, nil
}
func str(m map[string]any, k string) (string, error) {
	s, ok := m[k].(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("invalid %s", k)
	}
	return s, nil
}
func stamp(v any) (time.Time, error) {
	s, ok := v.(string)
	if !ok || !attributionUTCRE.MatchString(s) {
		return time.Time{}, errors.New("invalid UTC timestamp")
	}
	t, e := time.Parse(time.RFC3339Nano, s)
	if e != nil || t.Year() < 1 || t.Format("2006-01-02") == "" {
		return time.Time{}, errors.New("invalid UTC timestamp")
	}
	return t, nil
}
func canonical(s string) (string, error) {
	if len(s) == 0 || len(s) > 2048 {
		return "", errors.New("invalid task URL")
	}
	if p := bareRE.FindStringSubmatch(s); p != nil && !strings.Contains(p[1], "--") && len(p[2]) <= 100 {
		return s, nil
	}
	u, e := url.Parse(s)
	if e != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Opaque != "" {
		return "", errors.New("invalid task URL")
	}
	if u.Scheme == "https" && strings.EqualFold(u.Hostname(), "github.com") && githubRE.MatchString(u.EscapedPath()) {
		u.RawQuery = ""
		u.Fragment = ""
	}
	result := u.String()
	if len(result) > 2048 || result != s {
		return "", errors.New("noncanonical task URL")
	}
	return result, nil
}

// ValidTaskIdentity accepts only canonical HTTP(S) or validated unresolved
// owner/project/task-slug identities; it never infers a repository from either.
func ValidTaskIdentity(s string) bool {
	_, err := canonical(s)
	return err == nil
}
func parseAttributionRecord(line []byte, month, user string) (Record, error) {
	var root map[string]any
	if e := json.Unmarshal(line, &root); e != nil {
		return Record{}, e
	}
	if root["schema_version"] != float64(1) || root["record_type"] != "work" {
		return Record{}, errors.New("unsupported work schema")
	}
	id, e := str(root, "id")
	if e != nil || !idRE.MatchString(id) {
		return Record{}, errors.New("invalid record ID")
	}
	actor, e := obj(root["actor"])
	if e != nil {
		return Record{}, e
	}
	ak, e := str(actor, "kind")
	if e != nil {
		return Record{}, e
	}
	aid, e := str(actor, "id")
	if e != nil {
		return Record{}, e
	}
	name, e := str(actor, "name")
	if e != nil || name != user {
		return Record{}, errors.New("actor/storage login mismatch")
	}
	item, e := obj(root["work_item"])
	if e != nil {
		return Record{}, e
	}
	tk, e := str(item, "kind")
	if e != nil {
		return Record{}, e
	}
	tid, e := str(item, "id")
	if e != nil {
		return Record{}, e
	}
	if strings.HasPrefix(tid, "url:") {
		if _, e := canonical(strings.TrimPrefix(tid, "url:")); e != nil {
			return Record{}, errors.New("invalid URL-derived task ID")
		}
	}
	taskURL := ""
	if value, exists := item["url"]; exists {
		var ok bool
		taskURL, ok = value.(string)
		if !ok {
			return Record{}, errors.New("invalid task URL")
		}
		if _, e = canonical(taskURL); e != nil {
			return Record{}, e
		}
	}
	if strings.HasPrefix(tid, "url:") && taskURL != "" && strings.TrimPrefix(tid, "url:") != taskURL {
		return Record{}, errors.New("conflicting URL-derived task identity")
	}
	title, ok := item["title"].(string)
	if !ok || !validStoredWorkTitle(title) {
		return Record{}, errors.New("invalid title")
	}
	a, e := obj(root["activity"])
	if e != nil {
		return Record{}, e
	}
	state := a["state"]
	if state != "completed" && state != "running" {
		return Record{}, errors.New("invalid activity state")
	}
	local, e := str(a, "local_date")
	if e != nil || !dateRE.MatchString(local) || month != "" && !strings.HasPrefix(local, month+"-") {
		return Record{}, errors.New("invalid monthly partition")
	}
	if _, e = time.Parse("2006-01-02", local); e != nil {
		return Record{}, e
	}
	tz, e := str(a, "timezone")
	if e != nil || strings.TrimSpace(tz) != tz {
		return Record{}, errors.New("invalid timezone")
	}
	if _, e = time.LoadLocation(tz); e != nil {
		return Record{}, errors.New("invalid timezone")
	}
	start, e := stamp(a["started_at"])
	if e != nil {
		return Record{}, e
	}
	var end time.Time
	if state == "running" {
		value, exists := a["ended_at"]
		if !exists || value != nil {
			return Record{}, errors.New("invalid running end")
		}
	} else {
		end, e = stamp(a["ended_at"])
		if e != nil || end.Before(start) {
			return Record{}, errors.New("invalid completion")
		}
	}
	producer, e := obj(root["producer"])
	if e != nil {
		return Record{}, e
	}
	for _, k := range []string{"kind", "name", "version"} {
		if _, e = str(producer, k); e != nil {
			return Record{}, e
		}
	}
	desc, ok := root["description"].(string)
	if !ok || len([]rune(desc)) > 2000 {
		return Record{}, errors.New("invalid description")
	}
	if _, e = obj(root["metadata"]); e != nil {
		return Record{}, e
	}
	metrics, e := obj(root["metrics"])
	if e != nil {
		return Record{}, e
	}
	for name, v := range metrics {
		m, e := obj(v)
		if !attributionMetricRE.MatchString(name) || e != nil {
			return Record{}, errors.New("invalid metric")
		}
		switch x := m["value"].(type) {
		case string:
			_ = x
		case float64:
		default:
			return Record{}, errors.New("invalid metric value")
		}
		for _, k := range []string{"unit", "source"} {
			if _, e = str(m, k); e != nil {
				return Record{}, e
			}
		}
		switch m["aggregation"] {
		case "sum", "max", "min", "last", "none":
		default:
			return Record{}, errors.New("invalid aggregation")
		}
	}
	if ex, exists := root["execution"]; exists {
		m, e := obj(ex)
		if e != nil {
			return Record{}, e
		}
		if _, e = str(m, "id"); e != nil {
			return Record{}, e
		}
		if v, ok := m["session_id"]; ok {
			if _, ok = v.(string); !ok {
				return Record{}, errors.New("invalid session")
			}
		}
		if v, ok := m["parent_id"]; ok && v != nil {
			if _, ok = v.(string); !ok {
				return Record{}, errors.New("invalid parent")
			}
		}
		if v, ok := m["attempt"]; ok {
			f, ok := v.(float64)
			if !ok || f < 1 || f != float64(int64(f)) {
				return Record{}, errors.New("invalid attempt")
			}
		}
	}
	created, e := stamp(root["created_at"])
	if e != nil {
		return Record{}, e
	}
	updated, e := stamp(root["updated_at"])
	if e != nil || updated.Before(created) {
		return Record{}, errors.New("invalid lifecycle")
	}
	workDescription, _ := item["description"].(string)
	return Record{KnownMS: max(created.UnixMilli(), updated.UnixMilli(), end.UnixMilli()), WorkDescription: workDescription, ID: id, ActorKind: ak, ActorID: aid, TaskKind: tk, TaskID: tid, URL: taskURL, Title: title, Description: desc, StartUTC: start, EndUTC: end, running: state == "running"}, nil
}

// checkedChild opens a previously inspected directory from its parent's stable
// handle. Both the relative lookup and identity comparison reject a replacement.
func checkedChild(parent *os.Root, name, display string) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if err != nil {
		return nil, safeIO(err)
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("invalid snapshot directory")
	}
	if snapshotBeforeOpen != nil {
		snapshotBeforeOpen(display)
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, safeIO(err)
	}
	after, err := child.Stat(".")
	current, currentErr := parent.Lstat(name)
	if err != nil || currentErr != nil || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, current) || !os.SameFile(before, after) {
		child.Close()
		return nil, errors.New("snapshot directory replaced")
	}
	return child, nil
}

func checkedFile(parent *os.Root, name, display string) (*os.File, error) {
	before, err := parent.Lstat(name)
	if err != nil {
		return nil, safeIO(err)
	}
	if !before.Mode().IsRegular() {
		return nil, errors.New("invalid snapshot file")
	}
	if snapshotBeforeOpen != nil {
		snapshotBeforeOpen(display)
	}
	file, err := parent.Open(name)
	if err != nil {
		return nil, safeIO(err)
	}
	after, err := file.Stat()
	current, currentErr := parent.Lstat(name)
	if err != nil || currentErr != nil || !current.Mode().IsRegular() || !after.Mode().IsRegular() || !os.SameFile(before, current) || !os.SameFile(before, after) {
		file.Close()
		return nil, errors.New("snapshot file replaced")
	}
	return file, nil
}

func rootEntries(root *os.Root) ([]os.DirEntry, error) {
	file, err := root.Open(".")
	if err != nil {
		return nil, safeIO(err)
	}
	entries, readErr := file.ReadDir(maxSnapshotRecords + 1)
	if errors.Is(readErr, io.EOF) {
		readErr = nil
	}
	if readErr == nil && len(entries) == maxSnapshotRecords+1 {
		file.Close()
		return nil, ErrSnapshotLimit
	}
	closeErr := file.Close()
	if readErr != nil {
		return nil, safeIO(readErr)
	}
	if closeErr != nil {
		return nil, safeIO(closeErr)
	}
	return entries, nil
}

func authorizedRoot(abs string) (*os.Root, error) {
	base := filepath.VolumeName(abs) + string(filepath.Separator)
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, safeIO(err)
	}
	current := base
	for _, name := range strings.Split(strings.TrimPrefix(abs, base), string(filepath.Separator)) {
		if name == "" {
			continue
		}
		current = filepath.Join(current, name)
		next, err := checkedChild(root, name, current)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

// LoadDirectory reads bounded times/YYYY-MM/<login>.jsonl and, when present,
// active/<login>.json in dir. Valid running records never enter the completed
// projection or task-index totals. Completeness is an explicit caller assertion,
// never inferred from missing files or an empty directory.
// Neither marker authorizes a later consumer to infer deletions without a trusted
// complete-snapshot provenance/manifest outside this parser. Complete requires a
// consistent task index, but the caller still attests an unfiltered export.
func LoadDirectory(dir, login string, marker Completeness) (AttributionSnapshot, error) {
	if !attributionLoginRE.MatchString(login) || marker != Partial && marker != Complete || dir == "" {
		return AttributionSnapshot{}, errors.New("invalid scope or completeness")
	}
	abs, e := filepath.Abs(dir)
	if e != nil {
		return AttributionSnapshot{}, safeIO(e)
	}
	root, e := authorizedRoot(abs)
	if e != nil {
		return AttributionSnapshot{}, e
	}
	defer root.Close()
	entries, e := rootEntries(root)
	if e != nil {
		return AttributionSnapshot{}, safeIO(e)
	}
	dirs := []snapshotDirectory{{root, ".", entryNames(entries)}}
	filesSeen := []snapshotFile{}
	s := AttributionSnapshot{Completeness: marker, Records: []Record{}}
	var totalBytes, totalRecords int64
	seen := map[string]bool{}
	hasTimes := false
	hasActive := false
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			return AttributionSnapshot{}, errors.New("symlink in snapshot")
		}
		switch entry.Name() {
		case "times":
			if !entry.IsDir() {
				return AttributionSnapshot{}, errors.New("invalid times directory")
			}
			hasTimes = true
		case "active":
			if !entry.IsDir() {
				return AttributionSnapshot{}, errors.New("invalid active directory")
			}
			hasActive = true
		case ".clockoli":
			if !entry.IsDir() {
				return AttributionSnapshot{}, errors.New("invalid index directory")
			}
		default:
			return AttributionSnapshot{}, errors.New("unexpected snapshot entry")
		}
	}
	if !hasTimes {
		return AttributionSnapshot{}, errors.New("missing times directory")
	}
	timesRoot, e := checkedChild(root, "times", filepath.Join(abs, "times"))
	if e != nil {
		return AttributionSnapshot{}, e
	}
	defer timesRoot.Close()
	months, e := rootEntries(timesRoot)
	if e != nil {
		return AttributionSnapshot{}, safeIO(e)
	}
	dirs = append(dirs, snapshotDirectory{timesRoot, "times", entryNames(months)})
	for _, m := range months {
		if m.Type()&os.ModeSymlink != 0 || !m.IsDir() || !attributionMonthRE.MatchString(m.Name()) {
			return AttributionSnapshot{}, errors.New("invalid month directory")
		}
		monthRoot, e := checkedChild(timesRoot, m.Name(), filepath.Join(abs, "times", m.Name()))
		if e != nil {
			return AttributionSnapshot{}, e
		}
		defer monthRoot.Close()
		files, e := rootEntries(monthRoot)
		if e != nil {
			monthRoot.Close()
			return AttributionSnapshot{}, e
		}
		dirs = append(dirs, snapshotDirectory{monthRoot, filepath.Join("times", m.Name()), entryNames(files)})
		for _, f := range files {
			if f.Type()&os.ModeSymlink != 0 || !f.Type().IsRegular() || f.Name() != login+".jsonl" {
				return AttributionSnapshot{}, errors.New("invalid monthly file")
			}
			file, e := checkedFile(monthRoot, f.Name(), filepath.Join(abs, "times", m.Name(), f.Name()))
			if e != nil {
				return AttributionSnapshot{}, safeIO(e)
			}
			info, statErr := file.Stat()
			if statErr != nil || !info.Mode().IsRegular() {
				file.Close()
				return AttributionSnapshot{}, errors.New("invalid monthly file")
			}
			if info.Size() > maxSnapshotBytes-totalBytes {
				file.Close()
				return AttributionSnapshot{}, ErrSnapshotLimit
			}
			h := sha256.New()
			e = readMonthly(io.TeeReader(file, h), m.Name(), login, &s, seen, &totalBytes, &totalRecords)
			closeErr := file.Close()
			if e != nil {
				return AttributionSnapshot{}, e
			}
			if closeErr != nil {
				return AttributionSnapshot{}, safeIO(closeErr)
			}
			var digest [32]byte
			copy(digest[:], h.Sum(nil))
			filesSeen = append(filesSeen, snapshotFile{monthRoot, f.Name(), digest, maxSnapshotBytes})
		}
	}
	if hasActive {
		activeRoot, err := checkedChild(root, "active", filepath.Join(abs, "active"))
		if err != nil {
			return AttributionSnapshot{}, err
		}
		defer activeRoot.Close()
		activeFiles, err := rootEntries(activeRoot)
		if err != nil {
			return AttributionSnapshot{}, safeIO(err)
		}
		dirs = append(dirs, snapshotDirectory{activeRoot, "active", entryNames(activeFiles)})
		for _, entry := range activeFiles {
			if entry.Name() != login+".json" || !entry.Type().IsRegular() {
				return AttributionSnapshot{}, errors.New("invalid active file")
			}
			file, err := checkedFile(activeRoot, entry.Name(), filepath.Join(abs, "active", entry.Name()))
			if err != nil {
				return AttributionSnapshot{}, err
			}
			info, statErr := file.Stat()
			if statErr != nil || !info.Mode().IsRegular() {
				file.Close()
				return AttributionSnapshot{}, errors.New("invalid active file")
			}
			if info.Size() > maxRecordBytes+1 || info.Size() > maxSnapshotBytes-totalBytes {
				file.Close()
				return AttributionSnapshot{}, ErrSnapshotLimit
			}
			// The extension exports one pretty-printed JSON document for an
			// active timer. Only the monthly files use one record per line.
			body, readErr := io.ReadAll(io.LimitReader(file, maxRecordBytes+2))
			closeErr := file.Close()
			if readErr != nil {
				return AttributionSnapshot{}, safeIO(readErr)
			}
			if closeErr != nil {
				return AttributionSnapshot{}, safeIO(closeErr)
			}
			totalBytes += int64(len(body))
			totalRecords++
			if len(body) > maxRecordBytes+1 || totalBytes > maxSnapshotBytes || totalRecords > maxSnapshotRecords {
				return AttributionSnapshot{}, ErrSnapshotLimit
			}
			if int64(len(body)) != info.Size() || len(body) < 2 || body[len(body)-1] != '\n' {
				return AttributionSnapshot{}, errors.New("invalid active document")
			}
			// Keep the original single trailing newline and allow CRLF.
			doc := bytes.Trim(body[:len(body)-1], " \t\r")
			if len(doc) < 2 || doc[0] != '{' || doc[len(doc)-1] != '}' {
				return AttributionSnapshot{}, errors.New("invalid active document")
			}
			record, parseErr := parseAttributionRecord(body, "", login)
			if parseErr != nil || !record.running || seen[record.ID] {
				return AttributionSnapshot{}, errors.New("invalid active record")
			}
			seen[record.ID] = true
			digest := sha256.Sum256(body)
			filesSeen = append(filesSeen, snapshotFile{activeRoot, entry.Name(), digest, maxRecordBytes + 1})
		}
	}
	sort.Slice(s.Records, func(i, j int) bool { return s.Records[i].ID < s.Records[j].ID })
	indexPresent := false
	if _, e = root.Lstat(".clockoli"); e == nil {
		indexRoot, e := checkedChild(root, ".clockoli", filepath.Join(abs, ".clockoli"))
		if e != nil {
			return AttributionSnapshot{}, e
		}
		defer indexRoot.Close()
		files, e := rootEntries(indexRoot)
		if e != nil {
			return AttributionSnapshot{}, safeIO(e)
		}
		dirs = append(dirs, snapshotDirectory{indexRoot, ".clockoli", entryNames(files)})
		for _, f := range files {
			if f.Name() == "provisional-active-context.json" && f.Type().IsRegular() {
				file, openErr := checkedFile(indexRoot, f.Name(), filepath.Join(abs, ".clockoli", f.Name()))
				if openErr != nil {
					return AttributionSnapshot{}, safeIO(openErr)
				}
				h := sha256.New()
				n, readErr := io.Copy(h, io.LimitReader(file, (1<<20)+1))
				closeErr := file.Close()
				if readErr != nil || closeErr != nil || n > 1<<20 {
					return AttributionSnapshot{}, errors.New("invalid provisional context")
				}
				var digest [32]byte
				copy(digest[:], h.Sum(nil))
				filesSeen = append(filesSeen, snapshotFile{indexRoot, f.Name(), digest, 1 << 20})
				continue
			}
			if f.Name() == "attribution-relationships.json" && f.Type().IsRegular() {
				file, openErr := checkedFile(indexRoot, f.Name(), filepath.Join(abs, ".clockoli", f.Name()))
				if openErr != nil {
					return AttributionSnapshot{}, safeIO(openErr)
				}
				h := sha256.New()
				n, readErr := io.Copy(h, io.LimitReader(file, (256<<10)+1))
				closeErr := file.Close()
				if readErr != nil || closeErr != nil || n > 256<<10 {
					return AttributionSnapshot{}, errors.New("invalid relationship metadata")
				}
				var digest [32]byte
				copy(digest[:], h.Sum(nil))
				filesSeen = append(filesSeen, snapshotFile{indexRoot, f.Name(), digest, 256 << 10})
				continue
			}
			if f.Name() != "tasks.json" || !f.Type().IsRegular() {
				return AttributionSnapshot{}, errors.New("invalid task index file")
			}
			file, e := checkedFile(indexRoot, f.Name(), filepath.Join(abs, ".clockoli", f.Name()))
			if e != nil {
				return AttributionSnapshot{}, safeIO(e)
			}
			info, statErr := file.Stat()
			if statErr != nil || !info.Mode().IsRegular() {
				file.Close()
				return AttributionSnapshot{}, errors.New("invalid task index file")
			}
			if info.Size() > maxIndexBytes {
				file.Close()
				return AttributionSnapshot{}, ErrSnapshotLimit
			}
			b, e := io.ReadAll(io.LimitReader(file, maxIndexBytes+1))
			closeErr := file.Close()
			if e != nil || closeErr != nil {
				return AttributionSnapshot{}, errors.New("task index read failure")
			}
			if len(b) > maxIndexBytes {
				return AttributionSnapshot{}, ErrSnapshotLimit
			}
			if e = validateAttributionIndex(b, login, s.Records, marker); e != nil {
				return AttributionSnapshot{}, e
			}
			filesSeen = append(filesSeen, snapshotFile{indexRoot, f.Name(), sha256.Sum256(b), maxIndexBytes})
			if snapshotAfterRead != nil {
				snapshotAfterRead(filepath.Join(abs, ".clockoli", f.Name()))
			}
			indexPresent = true
		}
	} else if !os.IsNotExist(e) {
		return AttributionSnapshot{}, safeIO(e)
	}
	if marker == Complete && !indexPresent {
		return AttributionSnapshot{}, errors.New("complete snapshot requires task index")
	}
	if marker == Complete {
		if err := verifySnapshot(abs, filesSeen, dirs); err != nil {
			return AttributionSnapshot{}, err
		}
	}
	return s, nil
}

func readMonthly(file io.Reader, month, login string, s *AttributionSnapshot, seen map[string]bool, totalBytes, totalRecords *int64) error {
	r := bufio.NewReader(file)
	for {
		var line []byte
		for {
			part, err := r.ReadSlice('\n')
			*totalBytes += int64(len(part))
			if *totalBytes > maxSnapshotBytes || len(line)+len(part) > maxRecordBytes+1 {
				return ErrSnapshotLimit
			}
			line = append(line, part...)
			if err == bufio.ErrBufferFull {
				continue
			}
			if err == io.EOF {
				if len(line) != 0 {
					return errors.New("missing final newline")
				}
				return nil
			}
			if err != nil {
				return safeIO(err)
			}
			break
		}
		*totalRecords += 1
		if *totalRecords > maxSnapshotRecords || len(line)-1 > maxRecordBytes {
			return ErrSnapshotLimit
		}
		line = line[:len(line)-1]
		if len(bytes.TrimSpace(line)) == 0 {
			return errors.New("blank JSONL line")
		}
		record, err := parseAttributionRecord(line, month, login)
		if err != nil {
			return fmt.Errorf("invalid monthly record: %w", err)
		}
		if seen[record.ID] {
			return errors.New("duplicate record ID")
		}
		seen[record.ID] = true
		if !record.running {
			s.Records = append(s.Records, record)
		}
	}
}

func indexedIdentity(r Record, task string) bool {
	if r.URL != "" && r.URL != task {
		return false
	}
	if strings.HasPrefix(r.TaskID, "url:") {
		if strings.TrimPrefix(r.TaskID, "url:") != task {
			return false
		}
	} else if r.URL == "" {
		// A provider-native ID alone does not prove which index key it owns.
		return false
	}
	switch r.TaskKind {
	case "url":
		return true
	case "github_issue", "github_pr":
		u, err := url.Parse(task)
		if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "github.com") || u.Port() != "" {
			return false
		}
		p := githubRE.FindStringSubmatch(u.EscapedPath())
		if p == nil {
			return false
		}
		return (r.TaskKind == "github_issue" && p[1] == "issues") || (r.TaskKind == "github_pr" && p[1] == "pull")
	default:
		return false
	}
}

func validateAttributionIndex(b []byte, login string, records []Record, marker Completeness) error {
	var idx struct {
		Version      int    `json:"version"`
		StorageLogin string `json:"storageLogin"`
		Tasks        map[string]struct {
			TotalSeconds   int64    `json:"totalSeconds"`
			SessionCount   int      `json:"sessionCount"`
			RecordIDs      []string `json:"recordIds"`
			Title          *string  `json:"title"`
			TitleSourceID  string   `json:"titleSourceId"`
			TitleStartedAt string   `json:"titleStartedAt"`
		} `json:"tasks"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if e := dec.Decode(&idx); e != nil {
		return e
	}
	var extra any
	if e := dec.Decode(&extra); e != io.EOF {
		return errors.New("invalid task index trailing content")
	}
	if idx.Version != 1 || idx.StorageLogin != login || idx.Tasks == nil {
		return errors.New("invalid task index schema")
	}
	byID := map[string]Record{}
	for _, r := range records {
		byID[r.ID] = r
	}
	indexed := map[string]bool{}
	for task, summary := range idx.Tasks {
		if _, e := canonical(task); e != nil {
			return e
		}
		if summary.SessionCount < 1 || summary.TotalSeconds < 0 || len(summary.RecordIDs) != summary.SessionCount {
			return errors.New("invalid task summary")
		}
		if summary.Title != nil {
			if !idRE.MatchString(summary.TitleSourceID) {
				return errors.New("invalid title source")
			}
		} else if summary.TitleSourceID != "" || summary.TitleStartedAt != "" {
			return errors.New("orphan title metadata")
		}
		if summary.TitleStartedAt != "" {
			if _, e := stamp(summary.TitleStartedAt); e != nil {
				return e
			}
		}
		var sum int64
		last := ""
		titleFound := false
		for _, id := range summary.RecordIDs {
			if !idRE.MatchString(id) || id <= last || indexed[id] {
				return errors.New("invalid index record IDs")
			}
			last = id
			indexed[id] = true
			if id == summary.TitleSourceID {
				titleFound = true
			}
			if r, ok := byID[id]; ok {
				if !indexedIdentity(r, task) {
					return errors.New("index task mismatch")
				}
				seconds := r.EndUTC.Unix() - r.StartUTC.Unix()
				if r.EndUTC.Nanosecond() < r.StartUTC.Nanosecond() {
					seconds--
				}
				sum += seconds
			}
		}
		if summary.Title != nil && !titleFound {
			return errors.New("missing title source")
		}
		if marker == Complete && sum != summary.TotalSeconds {
			return errors.New("index total mismatch")
		}
	}
	for _, r := range records {
		if !indexed[r.ID] {
			return errors.New("record absent from index")
		}
	}
	if marker == Complete && len(indexed) != len(records) {
		return errors.New("index contains extra records")
	}
	return nil
}
