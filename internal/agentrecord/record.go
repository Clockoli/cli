// Package agentrecord defines the persistent AI records stored on a personal branch.
package agentrecord

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

const MaxFile = 16 << 20

type Task struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	URL  string `json:"url,omitempty"`
}
type Metric struct {
	Value       int64  `json:"value,string"`
	Unit        string `json:"unit"`
	Aggregation string `json:"aggregation"`
	Source      string `json:"source"`
}

// Measurement holds either a verified operation or one deduplicated native
// counter. Relations can cover multiple requests without allocating that
// physical measurement more than once.
type Measurement struct {
	Key       string            `json:"key"`
	Kind      string            `json:"kind"`
	Basis     string            `json:"basis,omitempty"`
	AtMS      int64             `json:"at_ms"`
	StartMS   *int64            `json:"start_ms,omitempty"`
	Model     string            `json:"model,omitempty"`
	Tasks     []Task            `json:"tasks,omitempty"`
	Requests  []string          `json:"requests,omitempty"`
	Reasoning *ReasoningConfig  `json:"reasoning,omitempty"`
	Metrics   map[string]Metric `json:"metrics,omitempty"`
}
type Record struct {
	Version            int              `json:"schema_version"`
	ID                 string           `json:"id"`
	SourceKey          string           `json:"source_key"`
	Agent              string           `json:"agent"`
	PrimaryModel       string           `json:"primary_model,omitempty"`
	PrimaryReasoning   *ReasoningConfig `json:"primary_reasoning,omitempty"`
	ParentUsagePending bool             `json:"parent_usage_pending,omitempty"`
	Date               string           `json:"date"`
	Timezone           string           `json:"timezone"`
	ObservedMS         int64            `json:"observed_ms"`
	StartMS            *int64           `json:"start_ms,omitempty"`
	EndMS              *int64           `json:"end_ms,omitempty"`
	Tasks              []Task           `json:"tasks"`
	Measurements       []Measurement    `json:"measurements,omitempty"`
	CreatedMS          int64            `json:"created_ms"`
	UpdatedMS          int64            `json:"updated_ms"`
}

const (
	Execution  = "ai.execution"
	Input      = "ai.tokens_input"
	Cached     = "ai.tokens_cached_input"
	CacheWrite = "ai.tokens_cache_write"
	Output     = "ai.tokens_output"
	Reasoning  = "ai.tokens_reasoning"
	Total      = "ai.tokens_total"
)

var (
	keyPattern   = regexp.MustCompile(`^ar1_[a-f0-9]{64}$`)
	ulidPattern  = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
	agentPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	taskSlug     = regexp.MustCompile(`^(?:[A-Z][A-Z0-9]{1,15}-[1-9][0-9]{0,9}|[a-f0-9]{32}|[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12})$`)
	githubTask   = regexp.MustCompile(`^https://github\.com/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+/(issues|pull)/[1-9][0-9]*(/changes)?$`)
	legacyTask   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/[1-9][0-9]*-[A-Za-z0-9][A-Za-z0-9_.-]{0,175}$`)
	modelPattern = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9_.-]*/)?[A-Za-z0-9][A-Za-z0-9_.:+-]*$`)
	allowedBasis = map[string]bool{"": true, "native-turn": true, "event-turn": true, "derived-worker": true, "derived-parent": true, "derived-prefix": true, "background-tool": true, "shared-turn": true, "hermes-session": true, "hermes-session-snapshot": true, "native-counter": true, "native-response": true}
)

// ValidModel accepts native identifiers, including custom and provider-qualified
// names. Paths, URLs and free-form labels cannot cross the Git boundary.
func ValidModel(value string) bool {
	return len(value) <= 128 && value != "mixed" && !strings.Contains(value, "..") && modelPattern.MatchString(value)
}

func TaskOrder(a, b Task) int {
	if v := strings.Compare(a.Kind, b.Kind); v != 0 {
		return v
	}
	if v := strings.Compare(a.ID, b.ID); v != 0 {
		return v
	}
	return strings.Compare(a.URL, b.URL)
}
func (t Task) Valid() bool {
	if !agentPattern.MatchString(strings.ReplaceAll(t.Kind, "_", "-")) {
		return false
	}
	if t.Kind == "url" {
		return t.ID == "url:"+t.URL && (githubTask.MatchString(t.URL) || legacyTask.MatchString(t.URL))
	}
	if t.Kind == "github_issue" || t.Kind == "github_pr" {
		if !githubTask.MatchString(t.URL) || t.ID != "url:"+t.URL {
			return false
		}
		return t.Kind == "github_pr" && strings.Contains(t.URL, "/pull/") || t.Kind == "github_issue" && strings.Contains(t.URL, "/issues/") && !strings.HasSuffix(t.URL, "/changes")
	}
	// Free-form task URLs and IDs can contain credentials, prompts or paths.
	// Other providers can use only the existing opaque task identity.
	return t.URL == "" && (taskSlug.MatchString(t.ID) || ulidPattern.MatchString(t.ID))
}
func NewMetric(name string, value int64) Metric {
	unit := "token"
	if name == Execution {
		unit = "millisecond"
	}
	return Metric{value, unit, "sum", "native"}
}
func metricValid(name string, m Metric) bool {
	switch name {
	case Execution, Input, Cached, CacheWrite, Output, Reasoning, Total:
		return m.Value >= 0 && m == NewMetric(name, m.Value)
	default:
		return false
	}
}
func CanonicalDate(ms int64, zone string) (string, error) {
	if !validMS(ms) || zone == "Local" || len(zone) > 64 || strings.Contains(zone, "..") {
		return "", errors.New("invalid AI calendar timezone or time")
	}
	l, err := time.LoadLocation(zone)
	if err != nil || zone == "" {
		return "", errors.New("invalid AI calendar timezone")
	}
	return time.UnixMilli(ms).In(l).Format(time.DateOnly), nil
}
func validMS(ms int64) bool { return ms >= 0 && ms <= 253402300799999 }
func validTasks(t []Task) bool {
	if len(t) == 0 || len(t) > 128 {
		return false
	}
	for i, v := range t {
		if !v.Valid() || i > 0 && TaskOrder(t[i-1], v) >= 0 {
			return false
		}
	}
	return true
}
func (r Record) Validate() error {
	bad := errors.New("invalid AI record shape or field")
	if r.Version != 1 || !ulidPattern.MatchString(r.ID) || !keyPattern.MatchString(r.SourceKey) || !agentPattern.MatchString(r.Agent) || !validTasks(r.Tasks) ||
		r.PrimaryModel != "" && !ValidModel(r.PrimaryModel) || !validMS(r.CreatedMS) || !validMS(r.UpdatedMS) || r.UpdatedMS < r.CreatedMS {
		return bad
	}
	if date, err := CanonicalDate(r.ObservedMS, r.Timezone); err != nil || date != r.Date {
		return bad
	}
	if r.StartMS != nil && !validMS(*r.StartMS) || r.EndMS != nil && (!validMS(*r.EndMS) || r.StartMS != nil && *r.EndMS < *r.StartMS) {
		return bad
	}
	if len(r.Measurements) > 20000 {
		return bad
	}
	for i, m := range r.Measurements {
		if !keyPattern.MatchString(m.Key) || i > 0 && r.Measurements[i-1].Key >= m.Key || !validMS(m.AtMS) || !allowedBasis[m.Basis] || !validTasks(m.Tasks) || m.Model != "" && !ValidModel(m.Model) && !(m.Kind == "operation" && m.Model == "mixed") {
			return bad
		}
		for j, q := range m.Requests {
			if !keyPattern.MatchString(q) || j > 0 && m.Requests[j-1] >= q {
				return bad
			}
		}
		if !slices.Contains(m.Requests, r.SourceKey) {
			return bad
		}
		for n, v := range m.Metrics {
			if !metricValid(n, v) {
				return bad
			}
		}
		dur, has := m.Metrics[Execution]
		switch m.Kind {
		case "operation":
			if len(m.Metrics) > 1 || len(m.Metrics) == 1 && !has {
				return bad
			}
			if m.StartMS != nil && (!validMS(*m.StartMS) || *m.StartMS > m.AtMS || !has || m.AtMS-*m.StartMS != dur.Value) {
				return bad
			}
		case "usage", "session_usage":
			if has || m.StartMS != nil || len(m.Metrics) == 0 {
				return bad
			}
		default:
			return bad
		}
	}
	return nil
}
func Path(date string) string {
	if len(date) != 10 {
		return ""
	}
	return "agents/" + date[:7] + "/" + date[8:] + ".jsonl"
}

var pathPattern = regexp.MustCompile(`^agents/[0-9]{4}-[0-9]{2}/[0-9]{2}\.jsonl$`)

func ValidPath(p string) bool {
	if !pathPattern.MatchString(p) {
		return false
	}
	_, err := time.Parse(time.DateOnly, p[7:14]+"-"+p[15:17])
	return err == nil
}
func Decode(path string, b []byte) ([]Record, error) {
	if !ValidPath(path) || len(b) == 0 || len(b) > MaxFile || b[len(b)-1] != '\n' {
		return nil, errors.New("invalid AI daily file")
	}
	scan := bufio.NewScanner(bytes.NewReader(b))
	scan.Buffer(make([]byte, 4096), MaxFile)
	var records []Record
	for scan.Scan() {
		line := scan.Bytes()
		d := json.NewDecoder(bytes.NewReader(line))
		d.DisallowUnknownFields()
		var r Record
		if !attributionprovider.UniqueJSON(line) || d.Decode(&r) != nil || d.Decode(new(any)) != io.EOF {
			return nil, errors.New("invalid AI daily record")
		}
		if r.PrimaryModel == "" || !r.PrimaryReasoning.Valid() || r.PrimaryReasoning.Evidence == WorkerLaunch {
			r.PrimaryReasoning = nil
		}
		for i := range r.Measurements {
			m := &r.Measurements[i]
			if !ValidModel(m.Model) || !m.Reasoning.Valid() {
				m.Reasoning = nil
			}
			if m.Tasks == nil {
				m.Tasks = r.Tasks
			}
			if m.Requests == nil {
				m.Requests = []string{r.SourceKey}
			}
		}
		if r.Validate() != nil || Path(r.Date) != path ||
			len(records) > 0 && records[len(records)-1].SourceKey >= r.SourceKey {
			return nil, errors.New("invalid AI daily record")
		}
		records = append(records, r)
	}
	return records, scan.Err()
}
func Encode(path string, records []Record) ([]byte, error) {
	if !ValidPath(path) {
		return nil, errors.New("invalid AI daily path")
	}
	records = slices.Clone(records)
	slices.SortFunc(records, func(a, b Record) int { return strings.Compare(a.SourceKey, b.SourceKey) })
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	for i, r := range records {
		if r.Validate() != nil || Path(r.Date) != path || i > 0 && records[i-1].SourceKey == r.SourceKey {
			return nil, errors.New("invalid AI daily record")
		}
		r.Measurements = slices.Clone(r.Measurements)
		for j := range r.Measurements {
			m := &r.Measurements[j]
			if slices.Equal(m.Tasks, r.Tasks) {
				m.Tasks = nil
			}
			if len(m.Requests) == 1 && m.Requests[0] == r.SourceKey {
				m.Requests = nil
			}
		}
		if err := e.Encode(r); err != nil {
			return nil, err
		}
		if b.Len() > MaxFile {
			return nil, errors.New("AI daily file too large")
		}
	}
	return b.Bytes(), nil
}
func NewULID(at int64) (string, error) {
	if at < 0 || at >= 1<<48 {
		return "", errors.New("invalid ULID time")
	}
	var data [16]byte
	for i := 5; i >= 0; i-- {
		data[i] = byte(at)
		at >>= 8
	}
	if _, err := rand.Read(data[6:]); err != nil {
		return "", err
	}
	return encodeULID(data), nil
}

// StableULID uses native request creation time and the already scoped opaque
// source key. A later re-confirmation can restore the same identity after an
// explicit removal, even without the publisher's local bookkeeping.
func StableULID(at int64, key string) (string, error) {
	if !keyPattern.MatchString(key) || at < 0 || at >= 1<<48 {
		return "", errors.New("invalid AI ULID identity")
	}
	var data [16]byte
	for i := 5; i >= 0; i-- {
		data[i] = byte(at)
		at >>= 8
	}
	if _, err := hex.Decode(data[6:], []byte(key[4:24])); err != nil {
		return "", err
	}
	return encodeULID(data), nil
}

func encodeULID(data [16]byte) string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	var encoded [26]byte
	for i := range encoded {
		var n byte
		for j := range 5 {
			bit := i*5 + j - 2
			n <<= 1
			if bit >= 0 {
				n |= (data[bit/8] >> uint(7-bit%8)) & 1
			}
		}
		encoded[i] = alphabet[n]
	}
	return string(encoded[:])
}

type Totals struct {
	Requests   int              `json:"requests"`
	Incomplete int              `json:"incomplete_requests"`
	ElapsedMS  int64            `json:"elapsed_ms"`
	Metrics    map[string]int64 `json:"metrics"`
	intervals  [][2]int64
}
type Report struct {
	Totals
	Tasks     map[string]*Totals `json:"by_task"`
	Agents    map[string]*Totals `json:"by_agent"`
	Models    map[string]*Totals `json:"by_model"`
	FirstDate string             `json:"first_date,omitempty"`
	LastDate  string             `json:"last_date,omitempty"`
}

func add(t *Totals, m Measurement) error {
	if t.Metrics == nil {
		t.Metrics = map[string]int64{}
	}
	for k, v := range m.Metrics {
		if t.Metrics[k] > math.MaxInt64-v.Value {
			return fmt.Errorf("AI metric overflow")
		}
		t.Metrics[k] += v.Value
	}
	if m.StartMS != nil {
		t.intervals = append(t.intervals, [2]int64{*m.StartMS, m.AtMS})
	}
	return nil
}
func finish(t *Totals) {
	slices.SortFunc(t.intervals, func(a, b [2]int64) int { return intCompare(a[0], b[0]) })
	var end int64
	for _, v := range t.intervals {
		if v[1] > end {
			t.ElapsedMS += v[1] - max(end, v[0])
			end = v[1]
		}
	}
	t.intervals = nil
}
func intCompare(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
func Analyze(records []Record) (Report, error) {
	out := Report{Tasks: map[string]*Totals{}, Agents: map[string]*Totals{}, Models: map[string]*Totals{}}
	ids, keys, measurements := map[string]bool{}, map[string]int{}, map[string]bool{}
	timed, tokens := map[string]bool{}, map[string]bool{}
	for i, r := range records {
		if _, ok := keys[r.SourceKey]; ok || ids[r.ID] || r.Validate() != nil {
			return out, errors.New("duplicate or invalid AI identity")
		}
		keys[r.SourceKey] = i
		ids[r.ID] = true
		if out.FirstDate == "" || r.Date < out.FirstDate {
			out.FirstDate = r.Date
		}
		if r.Date > out.LastDate {
			out.LastDate = r.Date
		}
		if out.Agents[r.Agent] == nil {
			out.Agents[r.Agent] = &Totals{}
		}
		for _, t := range r.Tasks {
			x := t.Kind + ":" + t.ID
			if out.Tasks[x] == nil {
				out.Tasks[x] = &Totals{}
			}
		}
	}
	for _, r := range records {
		for _, m := range r.Measurements {
			if measurements[m.Key] {
				return out, errors.New("duplicate AI measurement")
			}
			measurements[m.Key] = true
			for _, q := range m.Requests {
				if i, ok := keys[q]; !ok || records[i].Agent != r.Agent {
					return out, errors.New("orphaned AI measurement")
				}
				if _, ok := m.Metrics[Execution]; ok {
					timed[q] = true
				}
				if _, ok := m.Metrics[Total]; ok && m.Kind == "usage" {
					tokens[q] = true
				}
			}
			if e := add(&out.Totals, m); e != nil {
				return out, e
			}
			if e := add(out.Agents[r.Agent], m); e != nil {
				return out, e
			}
			if len(m.Metrics) > 0 {
				model := m.Model
				if model == "" {
					model = "unknown"
				}
				if out.Models[model] == nil {
					out.Models[model] = &Totals{}
				}
				if err := add(out.Models[model], m); err != nil {
					return out, err
				}
			}
			for _, t := range m.Tasks {
				present := false
				for _, q := range m.Requests {
					present = present || slices.Contains(records[keys[q]].Tasks, t)
				}
				if !present {
					return out, errors.New("measurement task is outside its confirmed requests")
				}
				x := out.Tasks[t.Kind+":"+t.ID]
				if x == nil {
					return out, errors.New("unknown measurement task")
				}
				if e := add(x, m); e != nil {
					return out, e
				}
			}
		}
	}
	for _, r := range records {
		totals := []*Totals{&out.Totals, out.Agents[r.Agent]}
		for _, task := range r.Tasks {
			totals = append(totals, out.Tasks[task.Kind+":"+task.ID])
		}
		for _, t := range totals {
			t.Requests++
			if !timed[r.SourceKey] || !tokens[r.SourceKey] {
				t.Incomplete++
			}
		}
	}
	finish(&out.Totals)
	for _, m := range []map[string]*Totals{out.Agents, out.Tasks, out.Models} {
		for _, t := range m {
			finish(t)
		}
	}
	return out, nil
}
