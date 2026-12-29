// Package attribution ranks local, unpersisted task candidates from bounded
// direct-user evidence. Candidates are proposals, not assignments or usage.
package attribution

import (
	"errors"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Relationship is a directed edge from its containing Task to TaskID. Only
// verified provider evidence observed by the activity time can affect ranking.
// Strength is a bounded provider confidence in (0,1]; it is never an assignment.
type Relationship struct {
	TaskID, Type, Source string
	Verified             bool
	ObservedMS           int64
	Strength             float64
}
type Task struct {
	ID, URL, Title, Description, Repository string
	CreatedMS                               int64
	Relationships                           []Relationship // Retrieval context only; never propagates attribution.
}
type Activity struct {
	ID, SessionID, TurnID, SourceID, Agent, Repository, Branch, Origin, Status string
	TimestampMS                                                                int64
	NativeEndMS                                                                *int64
	RequestChunks, PriorChunks, References                                     []string
	ActionReferences                                                           []string        // Transient, direct-user actionable URLs only.
	ActiveTaskIDs                                                              map[string]bool // Half-open imported time interval; never sole eligibility.
	Partial                                                                    bool
	ContextRevision                                                            string
}
type Candidate struct {
	ActivityID, TaskID string
	Rank               int
	Score              float64
	Evidence           []string // Categorical only: never raw prompt or task text.
	Partial            bool
}
type Report struct {
	Activities, PartialActivities, Candidates, ExactCandidates int
	TruncatedTasks                                             int
}

// Rank returns independent, deterministic proposals. budget limits
// lexical/FTS retrieval per task, never direct instruction/review URL hits.
// Zero means no budgeted retrieval; it does not suppress exact hits.
func Rank(tasks []Task, activities []Activity, ftsRanks map[string]map[string]int, budget int) ([]Candidate, Report, error) {
	var report Report
	if budget < 0 {
		return nil, report, errors.New("attribution: negative budget")
	}
	seenTasks := map[string]bool{}
	for _, t := range tasks {
		if t.ID == "" || seenTasks[t.ID] {
			return nil, report, errors.New("attribution: missing or duplicate task ID")
		}
		seenTasks[t.ID] = true
	}
	seenActivities := map[string]bool{}
	for _, a := range activities {
		if a.ID == "" || seenActivities[a.ID] {
			return nil, report, errors.New("attribution: missing or duplicate activity ID")
		}
		seenActivities[a.ID] = true
		report.Activities++
		if a.Partial {
			report.PartialActivities++
		}
	}
	type scored struct {
		c     Candidate
		exact bool
	}
	var result []Candidate
	for _, t := range tasks {
		var eligible []scored
		words := tokens(t.Title + " " + t.Description)
		for _, a := range activities {
			// Bound work independently of the number and length of chunks. Keep
			// both ends so a late instruction can survive long input.
			query := tokens(boundedChunks(a.RequestChunks, 4096))
			exact, kind := ResolveExact(a, t)
			overlap := 0
			for w := range query {
				if words[w] {
					overlap++
				}
			}
			fts := ftsRanks[a.ID][t.ID]
			if fts < 0 {
				fts = 0
			}
			if !exact && overlap == 0 && fts == 0 {
				continue
			}
			c := Candidate{ActivityID: a.ID, TaskID: t.ID, Partial: a.Partial}
			if exact {
				c.Score += 100
				c.Evidence = append(c.Evidence, kind)
			}
			if overlap > 0 {
				c.Score += float64(overlap) * 4
				c.Evidence = append(c.Evidence, "lexical_overlap")
			}
			if fts > 0 {
				c.Score += 2 + 2/float64(fts)
				c.Evidence = append(c.Evidence, "fts_rank")
			}
			if a.ActiveTaskIDs[t.ID] {
				c.Score += 2
				c.Evidence = append(c.Evidence, "time_interval")
			}
			if !exact {
				if strength := verifiedOneHopStrength(tasks, a, t.ID); strength > 0 {
					c.Score += 3 * strength
					c.Evidence = append(c.Evidence, "verified_github_relationship")
				}
			}
			if a.Repository != "" && t.Repository != "" && strings.EqualFold(a.Repository, t.Repository) {
				c.Score += 1
				c.Evidence = append(c.Evidence, "repository")
			}
			if a.TimestampMS > 0 && t.CreatedMS > 0 {
				days := math.Abs(float64(a.TimestampMS-t.CreatedMS)) / 86400000
				c.Score += 2 / (1 + days/7)
				c.Evidence = append(c.Evidence, "temporal_proximity")
			}
			eligible = append(eligible, scored{c, exact})
		}
		slices.SortFunc(eligible, func(x, y scored) int {
			if x.exact != y.exact {
				if x.exact {
					return -1
				}
				return 1
			}
			if x.c.Score > y.c.Score {
				return -1
			}
			if x.c.Score < y.c.Score {
				return 1
			}
			return strings.Compare(x.c.ActivityID, y.c.ActivityID)
		})
		used := 0
		rank := 0
		truncated := false
		for _, s := range eligible {
			if !s.exact {
				if used >= budget {
					truncated = true
					continue
				}
				used++
			} else {
				report.ExactCandidates++
			}
			rank++
			s.c.Rank = rank
			result = append(result, s.c)
		}
		if truncated {
			report.TruncatedTasks++
		}
	}
	report.Candidates = len(result)
	return result, report, nil
}

// verifiedOneHopStrength traverses only an outgoing edge from an independently
// exact source. Never treat the edge itself as evidence that a neighbor was worked.
func verifiedOneHopStrength(tasks []Task, a Activity, targetID string) float64 {
	var best float64
	for _, source := range tasks {
		if source.ID == targetID {
			continue
		}
		anchored, _ := ResolveExact(a, source)
		if !anchored {
			continue
		}
		for _, edge := range source.Relationships {
			if edge.TaskID != targetID || !edge.Verified || edge.Source != "github" || edge.ObservedMS <= 0 || a.TimestampMS <= 0 || edge.ObservedMS > a.TimestampMS || edge.Strength <= 0 || edge.Strength > 1 || math.IsNaN(edge.Strength) || math.IsInf(edge.Strength, 0) {
				continue
			}
			switch edge.Type {
			case "references", "closes", "review_of":
			default:
				continue
			}
			if edge.Strength > best {
				best = edge.Strength
			}
		}
	}
	return best
}

// ResolveExact accepts a URL in a direct request with a nearby action/review
// instruction, or an exact structured reference accompanying an explicit
// "this issue/PR" instruction. Prior context and linked tasks do not prove
// the current request's target.
func ResolveExact(a Activity, t Task) (bool, string) {
	target := canonicalURL(t.URL)
	if target == "" {
		return false, ""
	}
	for _, ref := range a.ActionReferences {
		if canonicalURL(ref) == target {
			return true, "direct_url_instruction"
		}
	}
	for _, chunk := range a.RequestChunks {
		if len(chunk) > 65536 {
			chunk = chunk[:32768] + " " + chunk[len(chunk)-32768:]
		}
		for _, match := range urlPattern.FindAllStringIndex(chunk, -1) {
			if canonicalURL(chunk[match[0]:match[1]]) != target {
				continue
			}
			before := strings.ToLower(chunk[max(0, match[0]-200):match[0]])
			after := strings.ToLower(chunk[match[1]:min(len(chunk), match[1]+120)])
			// Require an action attached to this URL, not merely an action elsewhere
			// in the request. The narrow English verbs deliberately abstain on unknown
			// phrasings; lexical ranking still works across languages.
			if directVerb.MatchString(before) || directAfter.MatchString(after) {
				return true, "direct_url_instruction"
			}
		}
	}
	uniqueRefs := map[string]bool{}
	for _, ref := range a.References {
		if u := canonicalURL(ref); u != "" {
			uniqueRefs[u] = true
		}
	}
	if len(uniqueRefs) == 1 && uniqueRefs[target] {
		for _, chunk := range a.RequestChunks {
			if len(chunk) <= 4096 && directThis.MatchString(chunk) {
				return true, "direct_structured_reference"
			}
		}
	}
	return false, ""
}

var directThis = regexp.MustCompile(`(?i)\b(?:fix|implement|review|resolve|test|address|work on)\s+(?:this|the)\s+(?:issue|pr|pull request)\b`)
var directVerb = regexp.MustCompile(`(?i)\b(?:fix|implement|build|work on|address|review|inspect|resolve|update|handle|complete|test|ship|please fix|please review)\b[^.!?\n]{0,100}$`)
var directAfter = regexp.MustCompile(`(?i)^\s*[,;:]?\s*(?:please\s+)?(?:fix|review|implement|resolve|test)\b`)
var urlPattern = regexp.MustCompile(`https?://[^\s<>"'\x60]+`)
var githubTaskPath = regexp.MustCompile(`^/[^/]+/[^/]+/(?:issues|pull)/[1-9][0-9]*/?$`)

// ExtractActionReferences keeps only canonical URLs whose same selected direct
// clause contains a nearby action. Call before redaction; never send the URLs
// to a provider or persist them. Fenced/quoted clauses must be removed first.
func ExtractActionReferences(clause string) []string {
	if len(clause) > 1024 {
		return nil
	}
	refs := []string{}
	seen := map[string]bool{}
	for _, match := range urlPattern.FindAllStringIndex(clause, -1) {
		url := canonicalURL(clause[match[0]:match[1]])
		if url == "" || seen[url] {
			continue
		}
		before := strings.ToLower(clause[max(0, match[0]-200):match[0]])
		after := strings.ToLower(clause[match[1]:min(len(clause), match[1]+120)])
		if directVerb.MatchString(before) || directAfter.MatchString(after) {
			refs = append(refs, url)
			seen[url] = true
			if len(refs) == 20 {
				break
			}
		}
	}
	return refs
}

func canonicalURL(s string) string {
	u, e := url.Parse(s)
	if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	// Only canonical GitHub issue/PR URLs discard navigation decorations.
	// Other HTTP(S) URLs retain punctuation, including query and fragment.
	if strings.EqualFold(u.Hostname(), "github.com") && u.Port() == "" {
		clean, err := url.Parse(strings.TrimRight(s, ".,;:!?)]}"))
		if err == nil && githubTaskPath.MatchString(clean.EscapedPath()) {
			clean.Host = "github.com"
			clean.Fragment = ""
			clean.RawQuery = ""
			clean.Path = strings.TrimSuffix(clean.Path, "/")
			return clean.String()
		}
	}
	return u.String()
}
func boundedChunks(chunks []string, limit int) string {
	var b strings.Builder
	for _, chunk := range chunks {
		if b.Len() >= limit {
			break
		}
		remaining := limit - b.Len()
		if len(chunk) > remaining {
			half := remaining / 2
			chunk = chunk[:half] + " " + chunk[len(chunk)-(remaining-half-1):]
		}
		b.WriteString(chunk)
		b.WriteByte(' ')
	}
	return b.String()
}
func tokens(s string) map[string]bool {
	out := map[string]bool{}
	var word []rune
	flush := func() {
		if len(word) > 1 {
			out[string(word)] = true
		}
		word = nil
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			word = append(word, unicode.ToLower(r))
		} else {
			flush()
		}
	}
	flush()
	return out
}

var (
	secretPattern = regexp.MustCompile(`(?i)\b(?:password|passwd|token|api[_-]?key|secret|authorization|bearer|credential)\s*[:=]\s*[^\s,;]+`)
	bearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[^\s,;]+`)
	keyPattern    = regexp.MustCompile(`\b(?:sk[-_][A-Za-z0-9_-]{6,}|gh[pousr]_[A-Za-z0-9_]{8,}|github_pat_[A-Za-z0-9_]{8,})\b`)
	emailPattern  = regexp.MustCompile(`(?i)\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b`)
	pathPattern   = regexp.MustCompile(`(?:/[^\s,;"'\x60]+){2,}|[A-Za-z]:\\[^\s,;"'\x60]+`)
	phonePattern  = regexp.MustCompile(`\+?\d[\d ()-]{8,}\d`)
)

// SanitizeDirectUser is a conservative display/preprocessing boundary, not a
// license to persist transcripts. Callers must restrict input to direct-user
// text; no source paths, tool output, or assistant responses are accepted.
func SanitizeDirectUser(text string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	text = secretPattern.ReplaceAllString(text, "[REDACTED]")
	text = bearerPattern.ReplaceAllString(text, "[REDACTED]")
	text = keyPattern.ReplaceAllString(text, "[REDACTED]")
	text = urlPattern.ReplaceAllString(text, "[REDACTED_URL]")
	text = emailPattern.ReplaceAllString(text, "[REDACTED_EMAIL]")
	text = pathPattern.ReplaceAllString(text, "[REDACTED_PATH]")
	text = phonePattern.ReplaceAllString(text, "[REDACTED_PHONE]")
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return ' '
		}
		return r
	}, text)
	if utf8.RuneCountInString(text) > maxRunes {
		return string([]rune(text)[:maxRunes])
	}
	return text
}
