package attributionparity

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

// A seed is independent evidence, never the result of a previous expansion.
type cue struct {
	ID                                                                            string
	Score                                                                         float64
	Rank                                                                          int
	Direct, Lexical, Related, Strong, Explicit, Adjacent, Container, Near, Titled bool
}
type turnEvidence struct {
	Row                            activity
	Safe                           bool
	Project, Text, Excerpt, Target string
	Terms                          map[string]bool
	Time                           time.Time
	Choices                        []cue
	Initial, Exact                 []string
}

var procedural = regexp.MustCompile(`(?i)^(?:(?:yes|ok(?:ay)?|sure|no|again|done|да|ага|ок|нет|давай|дальше|еще|ещё|продолжай)[\s.!,?]*|(?:please )?(?:commit|push|install|test|retest|retry|run tests|try again|запусти тесты|коммит|запушь|закоммить|проверь еще раз)(?: (?:it|again|the changes|теперь))?[.!]?)$`)
var unsafeTurn = regexp.MustCompile(`(?i)^\s*(?:/[\w-]+(?:\s|$)|\[important:|\[system\b|<[^>]+>|(?:internal|automated) (?:event|notification))`)

func newTurn(r activity, initial map[string]any) *turnEvidence {
	s := directText(r)
	t, _ := time.Parse(time.RFC3339Nano, r.UTC)
	parts, _ := instructionEvidence(stringsJSON(r.Chunks), instructionBudget)
	text := strings.Join(parts, " ")
	if h := visibleHeading(s); h != "" {
		s = h
	}
	safe := !t.IsZero() && r.Logical != "" && r.Repository.Valid && value(r.Repository) != "" && r.Partial == 0 && safeInstruction(s) && !unsafeTurn.MatchString(s) && SafeLocalInput(s) && len(parts) > 0 && !recognizableSecret.MatchString(s) && !privateAside.MatchString(s) && !opaqueValue.MatchString(s)
	if r.Agent == "codex" && (r.Status != "complete" && r.Status != "completed" || !r.Turn.Valid) {
		safe = false
	}
	a := &turnEvidence{Row: r, Text: text, Excerpt: truncateRunes(text, 240), Terms: words(text), Safe: safe, Time: t}
	for _, key := range sortedKeys(initial) {
		a.Initial = append(a.Initial, key)
		if initial[key].(map[string]any)["status"] == "deterministic" {
			a.Exact = append(a.Exact, key)
		}
	}
	for _, ref := range stringsJSON(r.Refs) {
		if !supportingRef(s, ref) {
			a.Target += ref + " "
		}
	}
	for _, m := range issueNumber.FindAllStringSubmatch(s, -1) {
		if !supportingRef(s, m[0]) {
			a.Target += "#" + m[1] + " "
		}
	}
	return a
}
func (a *turnEvidence) consider(id string, info map[string]any, c cue) {
	c.ID = id
	// Never take a score, directory suffix, branch or elapsed time as authority.
	row := a.Row
	if a.Project != "" {
		terms := strings.Split(info["canonical_url"].(string), "/")
		if len(terms) > 5 && strings.TrimSuffix(strings.ToLower(terms[4]), "-issues") == a.Project {
			row.Repository.String = a.Project
			c.Related = true
			c.Container = true
		}
	}
	if a.Safe && c.Related {
		c.Adjacent = workCandidate(row, info, map[string]any{"evidence": "adjacent_instruction"})
		c.Lexical = c.Adjacent && workCandidate(row, info, map[string]any{})
		title := strings.Split(info["title"].(string), " · ")[0]
		hits := intersection(words(scrubGeneral(title)), a.Terms)
		if c.Container {
			// No scope transfer to a new project. Require an actual matching
			// subject, not an incidental name inside a quotation.
			c.Lexical = c.Lexical && a.Terms[a.Project] && !quotation.MatchString(a.Text) && hits > 0 && (visibleHeading(directText(a.Row)) != "" || hits >= 2 || refClause.MatchString(a.Text))
		}
		for _, m := range issueNumber.FindAllStringSubmatch(value(a.Row.Title), -1) {
			if !c.Container && strings.HasSuffix(info["canonical_url"].(string), "/"+m[1]) && c.Adjacent {
				c.Titled = true
			}
		}
		c.Strong = c.Lexical && (c.Container || hits >= 2 || hits > 0 && c.Score >= 4 || c.Explicit)
	}
	for _, k := range a.Exact {
		if k == id {
			c.Direct = true
		}
	}
	a.Choices = append(a.Choices, c)
}
func orderTurns(turns []*turnEvidence) {
	sort.Slice(turns, func(i, j int) bool {
		a, b := turns[i].Row, turns[j].Row
		if a.Agent != b.Agent {
			return a.Agent < b.Agent
		}
		if a.Logical != b.Logical {
			return a.Logical < b.Logical
		}
		if a.UTC != b.UTC {
			return a.UTC < b.UTC
		}
		return a.Alias < b.Alias
	})
	for _, a := range turns {
		sort.Slice(a.Choices, func(i, j int) bool {
			x, y := a.Choices[i], a.Choices[j]
			if x.Score != y.Score {
				return x.Score > y.Score
			}
			if x.Rank != y.Rank {
				return x.Rank < y.Rank
			}
			return x.ID < y.ID
		})
	}
}

func cutSegment(p, a *turnEvidence, subject bool) bool {
	if p == nil || !a.Safe || !p.Safe || p.Row.Agent != a.Row.Agent || p.Row.Logical != a.Row.Logical || p.Row.Repository != a.Row.Repository || p.Row.Branch != a.Row.Branch || !p.Time.Before(a.Time) || changedSubject(a.Text) || a.Target != "" && a.Target != p.Target || len(a.Exact) > 0 {
		return true
	}
	shared := intersection(p.Terms, a.Terms)
	gap := a.Time.Sub(p.Time)
	if gap > 24*time.Hour || gap > 4*time.Hour && shared < 3 {
		return true
	}
	if !subject {
		return false
	}
	if p.Row.Turn.Valid && a.Row.Turn == p.Row.Turn {
		return false
	}
	if procedural.MatchString(a.Text) || followUp.MatchString(a.Text) || feedback.MatchString(a.Text) || resumeOnly.MatchString(a.Text) {
		return false
	}
	if shared < 1 || shared < 2 && len(a.Terms) > 12 {
		return true
	}
	return false
}

type segmentPolicy struct {
	Width                                     int
	Loose, OnlyVerified, Later, Relax, Hybrid bool
	Prior                                     map[string]string
}
type extension struct {
	Task, From  string
	Depth, Rank int
	Score       float64
}

func (a *turnEvidence) option(id string) (cue, bool) {
	for _, v := range a.Choices {
		if v.ID == id {
			return v, true
		}
	}
	return cue{}, false
}
func (s segmentPolicy) expand(turns []*turnEvidence, i int) (extensions []extension) {
	a := turns[i]
	if !a.Safe || len(a.Exact) > 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, id := range a.Initial {
		seen[id] = true
	}
	add := func(c cue, from string, depth int) {
		if !seen[c.ID] && len(seen) < 4 {
			extensions = append(extensions, extension{c.ID, from, depth, c.Rank, c.Score})
			seen[c.ID] = true
		}
	}
	// Test only independent seeds from this original sequence. No recursion.
	for d := 1; d <= s.Width; d++ {
		step := d
		if s.Later {
			step = -step
		}
		j := i - step
		if j < 0 || j >= len(turns) {
			break
		}
		p := turns[j]
		left := j
		if s.Later {
			left--
		}
		if cutSegment(turns[left], turns[left+1], !s.Loose && !s.Hybrid) || s.Hybrid && subjectBreak(turns, left+1) || a.Time.Sub(p.Time).Abs() > 24*time.Hour {
			break
		}
		prior := s.Prior[p.Row.Alias]
		if s.Hybrid && !s.OnlyVerified && prior == "" && len(p.Exact) == 0 && p.Target == "" && independent(p) {
			for _, c := range a.Choices {
				if c.Adjacent && c.Near {
					add(c, p.Row.Alias, step)
				}
			}
		}
		for _, c := range p.Choices {
			if !c.Adjacent || !(c.Direct || c.ID == prior || !s.OnlyVerified && c.Strong) {
				continue
			}
			local, ok := a.option(c.ID)
			if !ok || !local.Adjacent {
				continue
			}
			add(local, p.Row.Alias, step)
			break
		}
		if prior != "" || len(p.Exact) > 0 || p.Target != "" {
			break
		}
	}
	if s.Hybrid && !s.OnlyVerified && independent(a) {
		for _, c := range a.Choices {
			if c.Adjacent && c.Near {
				add(c, "", 0)
			}
		}
	}
	if s.Relax {
		for _, c := range a.Choices {
			if c.Lexical && (c.Container || c.Strong) {
				add(c, "", 0)
			}
		}
	}
	return extensions
}

func independent(a *turnEvidence) bool {
	for _, c := range a.Choices {
		if c.Strong || c.Titled {
			return true
		}
	}
	return false
}

// A disjoint substantive request ends the segment even without an issue
// reference. Look past a terse acknowledgement, never past a hard boundary.
func subjectBreak(turns []*turnEvidence, i int) bool {
	a := turns[i]
	if !cutSegment(turns[i-1], a, true) {
		return false
	}
	if len(a.Terms) <= 3 && turns[i].Time.Sub(turns[i-1].Time) <= time.Hour && strings.Contains(a.Text, "?") && progressQuestion.MatchString(a.Text) {
		return false
	}
	for j := i - 1; j >= 0 && i-j <= 4; j-- {
		p := turns[j]
		if cutSegment(p, turns[j+1], false) {
			break
		}
		if intersection(p.Terms, a.Terms) >= 2 {
			return false
		}
	}
	return true
}
