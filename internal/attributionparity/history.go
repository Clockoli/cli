package attributionparity

import (
	"database/sql"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Tasks contains prior verified decisions by activity alias, never expected
// answers. Groups maps selected native sources to unbranched conversations.
type ContinuationContext struct {
	SegmentMode     string // only for explicit offline preparations
	DesktopFolders  map[string]string
	segmentTasks    map[string]taskInfo
	GenericPrevious map[string]string // contiguous native human inputs from a granted generic source
	DirectOnly      bool
	Actions         map[string]string
	ConfirmRun      func(runURL, taskURL string) string
	Tasks           map[string]string
	Contextual      map[string]bool
	Groups          map[string]string
}

var changeSubject = regexp.MustCompile(`(?i)\b(?:switch(?:ing)? (?:to|projects?)|unrelated (?:work|task|project)|(?:new|different|another) (?:issue|task|project|repo)\b|personal (?:project|repo)|instead work on)\b|переключ|друг(?:ой|ую) (?:задач|проект)|новая задача`)
var issueNumber = regexp.MustCompile(`(?i)(?:\bissue\s*|\bpr\s*|^)#([0-9]+)\b`)
var timedFeedback = regexp.MustCompile(`(?i)\d+\s*(?:min(?:ute)?s?|hours?|seconds?|минут|час|секунд)`)
var progressQuestion = regexp.MustCompile(`(?i)\b(?:ETA|status|progress)\b|сколько ждать`)
var followUp = regexp.MustCompile(`(?i)^(?:please\s+)?(?:continue(?: with (?:the )?(?:work|implementation|fixes))?[.!]?$|resume[.!]?$|proceed[.!]?$|keep going|fix (?:the )?(?:remaining|these|those|it)|optimi[zs]e (?:the )?(?:implementation|it|this)|(?:re)?run (?:the )?(?:tests|checks)|install (?:it|the result)|status|progress|what.s left|give me (?:an? )?(?:update|report))\b|^(?:продолж|исправь остав|дай отч[её]т|покажи статус|запусти тест|установи результат)|\bETA\b`)
var privateAside = regexp.MustCompile(`(?i)\b(?:personal (?:side )?(?:account|project|repo)|in parallel (?:with|since)|in my free time)\b`)
var feedback = regexp.MustCompile(`(?i)\b(?:your (?:latest |last )?(?:response|report|implementation|changes)|previous (?:result|step|report)|the remaining (?:problem|issue|work)|this (?:implementation|feature|task)|same (?:task|issue)|nothing (?:shows|visible))\b|(?:этой задач|эта задач|этот проект|эту задач|ничего не вижу|всё ещё|все еще|дал тебе|используй мою)`)
var wrapperOnly = regexp.MustCompile(`(?i)^(?:# Files mentioned by the user:|<send_user_message_question_reply>|\[INTERNAL|Continue from the compressed conversation context above\. This marker exists because no human user turn|You've reached the maximum number of tool-calling iterations allowed\.)`)

func directText(r activity) string {
	return strings.TrimSpace(strings.Join(stringsJSON(r.Chunks), " "))
}
func safeInstruction(s string) bool {
	return s != "" && !generatedContext.MatchString(s) && !generalMachine.MatchString(s) && !wrapperOnly.MatchString(s) && !strings.HasPrefix(s, "<")
}

type conversation struct {
	anchor, last, subject activity
	task                  string
	steps                 int
	resumed               bool
	interrupted           bool
}

func differentTarget(r activity, url string) bool {
	s := directText(r)
	for _, ref := range stringsJSON(r.Refs) {
		if ref != url && !supportingRef(s, ref) {
			return true
		}
	}
	for _, ref := range issueNumber.FindAllStringSubmatch(s, -1) {
		if !strings.HasSuffix(url, "/"+ref[1]) && !supportingRef(s, ref[0]) {
			return true
		}
	}
	return false
}

func (c conversation) subjectOverlap(text string) int {
	shared := allTokens(directText(c.anchor)+" "+directText(c.subject), 6)
	return intersection(shared, allTokens(text, 6))
}

func (c conversation) related(r activity, url string) bool {
	s := directText(r)
	gap := parseTime(r.UTC).Sub(parseTime(c.last.UTC))
	if c.task == "" || gap <= 0 || c.steps >= 8 || parseTime(r.UTC).Sub(parseTime(c.anchor.UTC)) > 48*time.Hour || realSwitch.MatchString(s) || personalWork.MatchString(s) {
		return false
	}
	if r.Repository.Valid && c.last.Repository.Valid && r.Repository != c.last.Repository || r.Branch.Valid && c.last.Branch.Valid && r.Branch != c.last.Branch {
		return false
	}
	if r.Turn.Valid && r.Turn == c.last.Turn {
		return false
	}
	if m := namedProject.FindStringSubmatch(s); m != nil && strings.HasPrefix(s, "# ") && !projectMatches(m[1], url) && !supporting.MatchString(m[2]) {
		return false
	}
	if c.resumed {
		// Long checklists often share boilerplate across unrelated projects.
		chunks := stringsJSON(r.Chunks)
		if privateAside.MatchString(s) {
			return false
		}
		if len(chunks) > 0 && strings.HasPrefix(chunks[0], "# ") {
			if m := namedProject.FindStringSubmatch(chunks[0]); m != nil && !projectMatches(m[1], url) {
				return false
			}
		}
	}
	if c.interrupted {
		// Only independent subject evidence can resume the task. Never
		// inherit it from a terse follow-up across an unverified message.
		return r.Turn.Valid && r.Turn.String != "" && gap <= 24*time.Hour &&
			r.Repository == c.last.Repository && r.Branch == c.last.Branch &&
			c.subjectOverlap(s) >= 4
	}
	if gap > 24*time.Hour {
		return !differentTarget(r, url) && !changedSubject(s) && c.resumeHeading(r, url) != ""
	}
	if resumeOnly.MatchString(s) || progressQuestion.MatchString(directText(c.last)) && timedFeedback.MatchString(s) && utf8.RuneCountInString(s) < 180 {
		return true
	}
	// Require content overlap for substantial requests. Terse feedback and
	// workflow commands are meaningful only next to an established subject.
	n := c.subjectOverlap(s)
	if n >= 4 {
		return true
	}
	// A competing reference requires independent evidence of the subject.
	// It cannot veto a substantive follow-up, or inherit a terse directive.
	if differentTarget(r, url) || changedSubject(s) {
		return false
	}
	if utf8.RuneCountInString(s) > 300 {
		return n >= 2 && feedback.MatchString(s)
	}
	for _, part := range wireClause.Split(s, -1) {
		if followUp.MatchString(part) && supporting.MatchString(s) {
			return true
		}
	}
	return feedback.MatchString(s) || followUp.MatchString(s) || n >= 2 && resumeClause.MatchString(s)
}

func priorTaskOffers(db *sql.DB, h ContinuationContext, rows map[string]activity, offers map[string]map[string]any, tasks map[string]any, ranks map[string]map[string]map[string]any, result map[string]continuationEvidence) error {
	q, e := db.Query("SELECT activity_alias,source_id FROM activities")
	if e != nil {
		return e
	}
	defer q.Close()
	groups := map[string]string{}
	for q.Next() {
		var id, src string
		if e = q.Scan(&id, &src); e != nil {
			return e
		}
		groups[id] = h.Groups[src]
	}
	if e = q.Err(); e != nil {
		return e
	}
	// Also constrain the one-step lexical fallback to the verified branch.
	for id, c := range result {
		prev := stringsJSON(rows[id].Prior)
		if len(prev) > 0 && (groups[id] == "" || groups[prev[len(prev)-1]] != groups[id] || changedSubject(directText(rows[id])) || differentTarget(rows[id], tasks[c.task].(map[string]any)["canonical_url"].(string))) {
			delete(result, id)
			delete(offers[id], c.task)
			if len(offers[id]) == 0 {
				delete(offers, id)
			}
		}
	}
	carryVerified(h, groups, rows, offers, tasks, ranks, result)
	return nil
}

func carryVerified(h ContinuationContext, groups map[string]string, rows map[string]activity, offers map[string]map[string]any, tasks map[string]any, ranks map[string]map[string]map[string]any, result map[string]continuationEvidence) {
	ids := sortedKeys(rows)
	sort.SliceStable(ids, func(i, j int) bool { return rows[ids[i]].UTC < rows[ids[j]].UTC })
	// A verified contextual decision still needs the preceding evidence
	// that qualified it. Never use it to nominate itself on an append.
	anchors := h.Tasks
	states := map[string]conversation{}
	fallback := map[string]conversation{}
	for _, id := range ids {
		r := rows[id]
		if groups[id] == "" || r.Logical == "" {
			continue
		}
		key := r.Agent + "\x00" + r.Logical + "\x00" + groups[id]
		s := directText(r)
		if !safeInstruction(s) {
			continue
		}
		state := states[key]
		if state.task == "" && r.Agent == "codex" && r.Status == "completed" {
			if a, ok := handoff(r, rows, anchors, tasks); ok {
				state = a
			}
		}
		if r.Agent == "codex" && r.Status != "completed" {
			if r.Status != "aborted" || state.task == "" || !state.related(r, tasks[state.task].(map[string]any)["canonical_url"].(string)) {
				delete(states, key)
				delete(fallback, key)
			}
			continue
		}
		// Retained copies are not independent anchors or steps.
		if state.task != "" && r.UTC == state.last.UTC && s == directText(state.last) {
			if evidence, ok := result[state.last.Alias]; ok && evidence.task == state.task {
				if offers[id] == nil {
					offers[id] = map[string]any{}
				}
				if old, ok := offers[id][state.task].(map[string]any); !ok || old["evidence"] == "ranked_lexical_temporal" {
					offers[id][state.task] = offers[state.last.Alias][state.task]
					result[id] = evidence
				}
			}
			continue
		}
		confirmed := anchors[id]
		if confirmed != "" && tasks[confirmed] != nil && (!h.Contextual[id] || state.task != confirmed) {
			states[key] = conversation{anchor: r, last: r, subject: r, task: confirmed}
			delete(fallback, key)
			continue
		}
		if state.task == "" {
			continue
		}
		task := state.task
		info := tasks[task].(map[string]any)
		// Codex can deliver multiple user messages in one native turn.
		// Do not use an unlinked addition as context, or let it silently
		// discard a verified subject for the next independent request.
		last := state.last
		// On a growing file the latest decision may still be awaiting
		// replay. Only a currently verified link can supply the context.
		verified := state.anchor
		if anchors[last.Alias] == task {
			verified = last
		}
		if confirmed == "" && r.Agent == "codex" && r.Turn.Valid && r.Turn.String != "" && r.Turn == last.Turn &&
			anchors[verified.Alias] == task && r.Repository.Valid && r.Repository == last.Repository && r.Branch == last.Branch &&
			!changedSubject(s) && !realSwitch.MatchString(s) && !personalWork.MatchString(s) &&
			!differentTarget(r, info["canonical_url"].(string)) && len(referencedTasks(r, tasks)) == 0 {
			states[key] = conversation{anchor: verified, last: verified, subject: verified, task: task, interrupted: true}
			delete(fallback, key)
			continue
		}
		handover := state.anchor.Logical != r.Logical && state.steps == 0
		if !handover && !state.related(r, info["canonical_url"].(string)) {
			recent, ok := fallback[key]
			delete(fallback, key)
			if !ok || !recent.related(r, info["canonical_url"].(string)) {
				delete(states, key)
				if confirmed == task {
					states[key] = conversation{anchor: r, last: r, subject: r, task: task}
				}
				continue
			}
			state = recent
		}
		state.interrupted = false
		preceding := state.last
		actual, _ := instructionEvidence(stringsJSON(r.Chunks), instructionBudget)
		current := strings.Join(actual, " ")
		if parseTime(r.UTC).Sub(parseTime(state.last.UTC)) > 24*time.Hour && !handover {
			current = state.resumeHeading(r, info["canonical_url"].(string))
			state.resumed = true
		} else if state.resumed {
			current = resumedExcerpt(r, current)
		}
		if handover {
			current = handoffTitle(s)
			state.subject = r
		}
		if confirmed == task {
			fallback[key] = conversation{anchor: r, last: r, subject: r, task: task, resumed: state.resumed}
		}
		state.steps++
		state.last = r
		if utf8.RuneCountInString(s) > 300 {
			state.subject = r
		}
		states[key] = state
		// Excerpt ranking is never used to describe a confirmed predecessor.
		before, _ := instructionEvidence(stringsJSON(state.anchor.Chunks), 600)
		prior := strings.Join(before, " … ")
		if preceding.Alias != state.anchor.Alias {
			if near, _ := instructionEvidence(stringsJSON(preceding.Chunks), 500); len(near) > 0 && prior != "" {
				prior += " / Previous request: " + strings.Join(near, " … ")
			}
		}
		if current == "" || prior == "" {
			continue
		}
		if existing, ok := offers[id][task].(map[string]any); ok && (existing["status"] == "deterministic") {
			continue
		}
		if offers[id] == nil {
			offers[id] = map[string]any{}
		}
		rank := ranks[task][id]
		offers[id][task] = map[string]any{"status": "model_candidate", "rank": rank["rank"], "score": rank["score"], "evidence": "verified_continuation"}
		result[id] = continuationEvidence{task, current, "Prior linked task " + task + ": " + prior}
	}
}

// An explicit pasted handover may name both project and subject. Never
// follow the attachment path. Only use its visible heading, and only with
// an unambiguous recent task supported by the same named project and topic.
var pastedHeading = regexp.MustCompile(`(?:^| )## "# ([^"\n]{8,180})"`)

func visibleHeading(s string) string {
	if !strings.HasPrefix(s, "# Files pasted by the user:") {
		return ""
	}
	match := pastedHeading.FindAllStringSubmatch(s, 2)
	if len(match) != 1 || scrubGeneral(match[0][1]) != match[0][1] || strings.Contains(match[0][1], " omitted]") {
		return ""
	}
	return match[0][1]
}
func handoffTitle(s string) string {
	title := visibleHeading(s)
	if !resumeClause.MatchString(title) {
		return ""
	}
	return title
}
func handoff(r activity, rows map[string]activity, anchors map[string]string, tasks map[string]any) (conversation, bool) {
	heading := handoffTitle(directText(r))
	var found conversation
	if heading == "" || changeSubject.MatchString(heading) {
		return found, false
	}
	topic := allTokens(heading, 6)
	for word := range topic {
		if resumeClause.MatchString(word) || word == "development" || word == "implementation" {
			delete(topic, word)
		}
	}
	for id, task := range anchors {
		prev, ok := rows[id]
		if !ok || prev.Logical == r.Logical || tasks[task] == nil {
			continue
		}
		age := parseTime(r.UTC).Sub(parseTime(prev.UTC))
		project := strings.ToLower(value(prev.Repository))
		if age <= 0 || age > 48*time.Hour || len(project) < 4 || !topic[project] || !strings.Contains(strings.ToLower(tasks[task].(map[string]any)["canonical_url"].(string)), "/"+project) || intersection(topic, allTokens(directText(prev), 6)) < 3 {
			continue
		}
		if found.task != "" && found.task != task {
			return conversation{}, false
		}
		if prev.UTC > found.anchor.UTC {
			found = conversation{anchor: prev, last: prev, subject: prev, task: task}
		}
	}
	return found, found.task != ""
}
