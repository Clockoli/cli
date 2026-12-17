//go:build clockoli_real_eval

package attributionparity

import (
	"strings"
	"time"
)

// The offline projection carries no labels or inferred relationships. Scope
// is determined before selecting a window, rank or number of offers.
type activeEvidence struct {
	Order, Allowed, References          []string
	Text, Reason                        string
	Boundary, Switch, Follow, Container bool
}

func projectActive(turns []*turnEvidence, i int, tasks map[string]studyTask, owners map[string]string) *activeEvidence {
	a := turns[i]
	r := a.Row
	s := directText(r)
	heading := visibleHeading(s)
	if heading != "" {
		s = heading
	}
	d := &activeEvidence{Boundary: true, Container: a.Project != "", Switch: changedSubject(a.Text) || a.Target != "", Follow: procedural.MatchString(a.Text) || followUp.MatchString(a.Text) || feedback.MatchString(a.Text) || resumeOnly.MatchString(a.Text)}
	if i > 0 {
		d.Boundary = cutSegment(turns[i-1], a, false) || subjectBreak(turns, i)
	}
	for _, c := range a.Choices {
		d.Order = append(d.Order, c.ID)
		if c.Explicit {
			d.References = append(d.References, c.ID)
		}
	}
	switch {
	case r.Partial != 0 || r.Status == "aborted" || r.Status == "conflict" || r.Status == "incomplete":
		d.Reason = "incomplete"
	case strings.HasPrefix(strings.ToLower(s), "[background process ") || !safeInstruction(s) || unsafeTurn.MatchString(s):
		d.Reason = "origin"
	case !SafeLocalInput(s) || recognizableSecret.MatchString(s) || privateAside.MatchString(s) || opaqueValue.MatchString(s):
		d.Reason = "privacy"
	case !r.Repository.Valid || value(r.Repository) == "":
		d.Reason = "missing project"
	case !a.Safe:
		d.Reason = "native verification"
	default:
		d.Reason = "unverified project"
		// The desktop folder is a neutral container. Require a corroborating
		// human subject on this turn. Do not trust mutable session titles.
		if d.Container && !corroborated(turns, i) {
			d.Reason = "uncorroborated container"
			return d
		}
		for _, c := range a.Choices {
			if !c.Adjacent || (!c.Container && d.Container) {
				continue
			}
			parts := strings.Split(strings.ToLower(tasks[c.ID].URL), "/")
			if len(parts) < 7 || owners[strings.TrimSuffix(parts[4], "-issues")] != parts[3] {
				continue
			}
			d.Allowed = append(d.Allowed, c.ID)
		}
		if len(d.Allowed) > 0 {
			d.Text = segmentText(a.Text)
			if heading != "" {
				d.Text = segmentText(heading)
			}
			if d.Text == "" || !SafeLocalInput(d.Text) {
				d.Reason = "redaction"
				d.Allowed = nil
				d.Text = ""
			} else {
				d.Reason = ""
			}
		}
	}
	return d
}

// An uninterrupted native segment may carry a human-confirmed project
// heading, never a predicted task. Stop on project, subject or safety changes.
func corroborated(turns []*turnEvidence, i int) bool {
	a := turns[i]
	for j := i; j >= 0 && i-j <= 12; j-- {
		p := turns[j]
		if !p.Safe || p.Project != a.Project || a.Time.Sub(p.Time) > 24*time.Hour {
			return false
		}
		if j < i && (cutSegment(p, turns[j+1], false) || subjectBreak(turns, j+1)) {
			return false
		}
		if p.Terms[a.Project] && !quotation.MatchString(p.Text) && (visibleHeading(directText(p.Row)) != "" || refClause.MatchString(p.Text)) {
			return true
		}
	}
	return false
}
