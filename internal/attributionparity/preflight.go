package attributionparity

import (
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/attributionprivacy"
)

var refClause = regexp.MustCompile(`(?i)\b(?:please|read|review|fix|implement|work on|investigate|look at|check|analy[sz]e|evaluate)\b|(?:почитай|посмотри|изучи|проверь|сделай|исправь|разбери|оцен[иь]|подтверди)`)
var related = regexp.MustCompile(`(?i)\b(?:depends? on|dependency|related|see also|compare|similar to|linked to|blocks?)\b|(?:зависит|связан|похож|сравни)`)
var review = regexp.MustCompile(`(?i)\b(?:review|audit|evaluate|read|look at|check)\b|(?:почитай|посмотри|изучи|проверь|оцен[иь]|подтверди)`)
var synthetic = regexp.MustCompile(`(?i)^\s*(?:\[IMPORTANT:|\[INTERNAL NOTIFICATION|\[ASYNC DELEGATION|\[CONTEXT COMPACTION|\[System:|#\s*AGENTS\.md instructions|Write a Git commit message for the supplied changes\.)`)
var machine = regexp.MustCompile(`(?i)^\s*(?:\d{4}-\d\d-\d\dT\d\d:\d\d:|\+\s+(?:export|token=|source=|set\s+-)|Waiting for the cluster test|\{\s*"(?:card|data|results)"\s*:)`)
var generalMachine = regexp.MustCompile(`(?i)^\s*(?:\d{4}-\d\d-\d\dT\d\d:\d\d:\S+\s+\[?(?:DEBUG|INFO|WARN|ERROR|TRACE)\b|\+\s+(?:export|token=|source=|set\s+-)|Waiting for the cluster test|\{\s*"(?:card|data|results)"\s*:)`)
var localPath = regexp.MustCompile(`(?i)(?:file://)?/(?:Users|home|private|var|tmp|opt|root|Volumes)/(?:[^\s,;"<>\]\)]+)`)
var privateRepo = regexp.MustCompile(`(?i)\bmanticoresoftware/clockoli-data\b`)
var recognizableSecret = regexp.MustCompile(`(?i)(?:\bauthorization:\s*bearer\s+|\b(?:api[_-]?key|access[_-]?token|secret|password|token)["']?\s*[:=]\s*)(?:"[^"]*"?|'[^']*'?|[^\s,;"<>]+)|\b(?:gh[pousr]_[A-Za-z0-9_]{15,}|github_pat_[A-Za-z0-9_]{15,}|sk-[A-Za-z0-9_-]{16,})\b`)
var wireLink = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"']+`)
var wireEmail = regexp.MustCompile(`(?i)\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)

// These are native or integration envelope markers. A heading, summary,
// pasted instruction or reference to Clockoli is not invocation provenance.
var generatedContext = regexp.MustCompile(`(?i)^\s*(?:<environment_context>|\[INTERNAL NOTIFICATION|\[ASYNC DELEGATION|\[CONTEXT COMPACTION|\[System:|#\s*AGENTS\.md instructions)|<!--\s*air-session-notes?:`)
var wireClause = regexp.MustCompile(`[.!?;\n]+(?:\s+|$)`)
var continuation = regexp.MustCompile(`(?i)^\s*(?:ок\b|давай\b|продолж|сделай\b|исправь\b|посмотри\b|проверь\b|fix\b|continue\b|proceed\b|implement\s+the\s+proposed)`)

func russianContinuation(text string) bool {
	s := strings.ToLower(strings.TrimLeft(text, " \t\r\n"))
	if strings.HasPrefix(s, "продолж") {
		return true
	}
	for _, prefix := range []string{"ок", "давай", "сделай", "исправь", "посмотри", "проверь"} {
		if strings.HasPrefix(s, prefix) {
			rest := []rune(strings.TrimPrefix(s, prefix))
			if len(rest) == 0 || !(unicode.IsLetter(rest[0]) || unicode.IsDigit(rest[0]) || rest[0] == '_') {
				return true
			}
		}
	}
	return false
}

func scrub(s string) string {
	return localPath.ReplaceAllString(privateRepo.ReplaceAllString(s, "[private repository omitted]"), "[private_path omitted]")
}
func scrubGeneral(s string) string {
	s = attributionprivacy.RedactPassword(s)
	return wireEmail.ReplaceAllString(wireLink.ReplaceAllString(recognizableSecret.ReplaceAllString(scrub(s), "[credential omitted]"), "[link omitted]"), "[email omitted]")
}

// GeneralProviderDisplayTitle is the final transport boundary for task titles.
// Local canonical task identities are never derived from its redacted value.
func GeneralProviderDisplayTitle(title string) string { return scrubGeneral(title) }
func exactDecision(text, url string, refs []string) string {
	return referenceDecision(text, url, refs, false)
}

// A second-person assignment with an infinitive is a direct instruction
// in Russian. A bare infinitive or a noun describing a task isn't.
var assignment = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])(?:твоя|ваша)\s+задача\s*(?:[—–:-]\s*)?(посмотреть|изучить|проверить|разобрать|оценить|исправить|реализовать|добавить|сделать)(?:$|[^\pL\pN_])`)
var assignmentAmbiguous = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])(?:не|пример|например|образец|друг(?:ой|ую|ая|ое|ого)|вместо|цитата|справочно)(?:$|[^\pL\pN_])`)

func referenceDecision(text, url string, refs []string, general bool) string {
	seen := stringSet(refs)
	if !seen[url] || len(seen) > 1 || !strings.Contains(text, url) {
		return "no_strong_exact_instruction"
	}
	if general && supportingRef(text, url) {
		return "mention_or_ambiguous"
	}
	for _, loc := range regexp.MustCompile(regexp.QuoteMeta(url)).FindAllStringIndex(text, -1) {
		start, end := utf8.RuneCountInString(text[:loc[0]])-140, utf8.RuneCountInString(text[:loc[1]])+220
		runes := []rune(text)
		if start < 0 {
			start = 0
		}
		if end > len(runes) {
			end = len(runes)
		}
		clause := string(runes[start:end])
		if related.MatchString(clause) {
			continue
		}
		if general {
			if match := assignment.FindStringSubmatch(clause); match != nil {
				// Some legacy imperative stems also prefix infinitives.
				// A rejected assignment must never fall through to those.
				if assignmentAmbiguous.MatchString(clause) {
					continue
				}
				switch strings.ToLower(match[1]) {
				case "исправить", "реализовать", "добавить", "сделать":
					return "direct_implementation"
				default:
					return "direct_review_or_investigation"
				}
			}
		}
		if refClause.MatchString(clause) {
			if review.MatchString(clause) {
				return "direct_review_or_investigation"
			}
			return "direct_implementation"
		}
	}
	return "mention_or_ambiguous"
}
func salient(chunks []string, terms map[string]bool, limit int) ([]string, bool) {
	type scored struct{ i, n int }
	scores := make([]scored, len(chunks))
	chosen := map[int]bool{}
	for i, s := range chunks {
		scores[i] = scored{i, intersection(terms, allTokens(s, 2))}
	}
	if len(chunks) > 0 {
		chosen[0] = true
		chosen[len(chunks)-1] = true
	}
	sort.Slice(scores, func(i, j int) bool {
		if scores[i].n != scores[j].n {
			return scores[i].n > scores[j].n
		}
		return scores[i].i < scores[j].i
	})
	for _, s := range scores {
		if s.n > 0 {
			chosen[s.i] = true
		}
		if len(chosen) >= 5 {
			break
		}
	}
	out := []string{}
	total := 0
	partial := len(chosen) < len(chunks)
	for i, s := range chunks {
		if !chosen[i] {
			continue
		}
		length := utf8.RuneCountInString(s)
		if total+length > limit {
			partial = true
			continue
		}
		out = append(out, s)
		total += length
	}
	return out, partial
}

// A general lexical match may occur in the middle of a user turn. Do not
// transmit the unrelated first/last segments retained by frozen parity.
func salientGeneral(chunks []string, terms map[string]bool, limit int) ([]string, bool) {
	// Rank only text that can actually appear on the wire. A link or IDE
	// attachment may match locally but is never a user instruction.
	type excerpt struct {
		text string
		hits map[string]bool
	}
	var candidates []excerpt
	seen := map[string]bool{}
	clauses := 0
	for _, chunk := range chunks {
		if generatedContext.MatchString(chunk) {
			clauses++
			continue
		}
		for _, part := range wireClause.Split(scrubGeneral(chunk), -1) {
			part = strings.TrimSpace(part)
			if part == "" || privateAside.MatchString(part) {
				continue
			}
			clauses++
			if seen[part] || utf8.RuneCountInString(part) > limit {
				continue
			}
			seen[part] = true
			hits := words(part)
			for word := range hits {
				if !terms[word] || word == "omitted" || word == "link" || word == "credential" {
					delete(hits, word)
				}
			}
			if len(hits) > 0 {
				candidates = append(candidates, excerpt{part, hits})
			}
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return len(candidates[i].hits) > len(candidates[j].hits) })
	var out []string
	for _, item := range candidates {
		if len(out) == 2 {
			break
		}
		if len(item.hits) == 1 {
			// A strong admitted request may distribute its terms across
			// sentences. Only send singles as a pair with distinct evidence.
			if len(candidates[0].hits) > 1 || len(out) > 0 && intersection(candidates[0].hits, item.hits) != 0 {
				continue
			}
		}
		if n := utf8.RuneCountInString(item.text); n <= limit {
			out = append(out, item.text)
			limit -= n
		}
	}
	if len(out) == 1 && len(candidates[0].hits) == 1 {
		return nil, true
	}
	return out, len(out) < clauses
}

// batchMetadata retains all validated offers (including deterministic pairs)
// and only relationships incident to model options. A second-hop edge does
// not make an unrelated task relevant to the provider.
func batchMetadata(catalog, relationships, cases []any, traceOffers ...map[string]map[string]any) ([]any, []any) {
	offered := map[string]bool{}
	for _, c := range cases {
		for _, id := range c.(map[string]any)["task_options"].([]string) {
			offered[id] = true
		}
	}
	relevant := map[string]bool{}
	for id := range offered {
		relevant[id] = true
	}
	for _, byActivity := range traceOffers {
		for _, offers := range byActivity {
			for id := range offers {
				relevant[id] = true
			}
		}
	}
	edges := []any{}
	for _, raw := range relationships {
		edge := raw.(map[string]any)
		from, to := edge["from_id"].(string), edge["to_id"].(string)
		if offered[from] || offered[to] {
			edges = append(edges, raw)
			relevant[from], relevant[to] = true, true
		}
	}
	tasks := []any{}
	for _, raw := range catalog {
		if relevant[raw.(map[string]any)["id"].(string)] {
			tasks = append(tasks, raw)
		}
	}
	return tasks, edges
}

const GeneralLexicalPolicy = "general-lexical-v7"

func preflight(db *sql.DB, retr map[string]any, graphPath string) (map[string]any, map[string]any, error) {
	return preflightWithPolicy(db, retr, graphPath, "")
}

func preflightWithPolicy(db *sql.DB, retr map[string]any, graphPath, policy string, history ...ContinuationContext) (map[string]any, map[string]any, error) {
	if policy != "" && policy != GeneralLexicalPolicy {
		return nil, nil, fmt.Errorf("unknown matching policy")
	}
	// Retrieval is cohort-bounded, but predecessor lookup must use the same
	// bounds even when a reused activity index contains older session rows.
	bounds := retr["policy"].(map[string]any)["activity_cohort_utc"].([]string)
	_, start, e := cohortBound(bounds[0], frozenCohortStart)
	if e != nil {
		return nil, nil, e
	}
	_, cutoff, e := cohortBound(bounds[1], frozenCutoff)
	if e != nil {
		return nil, nil, e
	}
	queryStart, queryCutoff := start.UTC().Format("2006-01-02T15:04:05.000Z"), cutoff.UTC().Format("2006-01-02T15:04:05.000Z")
	// Retrieval keeps the frozen defaults literal for parity.
	if bounds[0] == frozenCohortStart {
		queryStart = frozenCohortStart
	}
	if bounds[1] == frozenCutoff {
		queryCutoff = frozenCutoff
	}
	records, e := readActivities(db, true, queryStart, queryCutoff)
	if e != nil {
		return nil, nil, e
	}
	tasks := retr["tasks"].(map[string]any)
	offers := map[string]map[string]any{}
	rankMaps := map[string]map[string]map[string]any{}
	for task, raw := range tasks {
		info := raw.(map[string]any)
		ranks := map[string]map[string]any{}
		for _, v := range info["ranked_all"].([]map[string]any) {
			ranks[v["activity_alias"].(string)] = v
		}
		rankMaps[task] = ranks
	}
	counts := map[string]int{}
	pruned := map[string]int{}
	for _, task := range sortedKeys(tasks) {
		info := tasks[task].(map[string]any)
		url := info["canonical_url"].(string)
		parts := strings.Split(url, "/")
		project := ""
		if len(parts) >= 5 {
			project = strings.TrimSuffix(strings.ToLower(parts[4]), "-issues")
		}
		title := info["title"].(string)
		for _, a := range info["offers"].(map[string][]string)["200"] {
			h := rankMaps[task][a]
			r := records[a]
			text := strings.Join(stringsJSON(r.Chunks), " ")
			titleTokens := allTokens(title, 4)
			contents := allTokens(text, 2)
			strongTitle := intersection(titleTokens, contents) >= 2
			projectMention := project != "" && strings.Contains(strings.ToLower(text), project)
			metaRelated := h["repository_hint"].(bool) || h["branch_hint"].(bool)
			explicit := h["explicit_reference"].(bool)
			wrapper := synthetic.MatchString(text) || machine.MatchString(text)
			if policy == GeneralLexicalPolicy {
				wrapper = generatedContext.MatchString(text) || generalMachine.MatchString(text) || strings.HasPrefix(strings.TrimSpace(text), "<send_user_message_question_reply>")
				if r.Agent == "codex" && (r.Status == "incomplete" || r.Status == "aborted" || r.Status == "conflict") {
					pruned["unfinished_or_ambiguous_turn"]++
					continue
				}
			}
			if wrapper {
				pruned["synthetic_or_machine_output_not_direct_instruction"]++
				continue
			}
			trim := strings.Trim(text, " \n\t")
			if trim == "" || text == "[fenced code omitted]" || text == "[inline code omitted]" || text == "[diff truncated]" {
				pruned["content_redacted_no_instruction_left"]++
				continue
			}
			relatedEnough := explicit || (metaRelated && h["term_overlap"].(int) >= 1) || (strongTitle && (projectMention || h["title_overlap"].(int) >= 2) && h["term_overlap"].(int) >= 3)
			if policy == GeneralLexicalPolicy {
				// Direct-user lexical agreement does not need a repository,
				// project or temporal match. Keep independently supported
				// repository/title evidence, but never treat a mismatch as a veto.
				// Slugs do not establish identity.
				relatedEnough = relatedEnough ||
					(h["lexical_seed_rank"] != nil && h["term_overlap"].(int) >= 3 && intersection(words(wireLink.ReplaceAllString(title, "")), words(wireLink.ReplaceAllString(text, ""))) >= 3)
			} else if r.Repository.Valid && !metaRelated && !explicit && !(projectMention && strongTitle && h["term_overlap"].(int) >= 4) {
				relatedEnough = false
			}
			if !relatedEnough {
				pruned["insufficient_relevance_for_private_transmission"]++
				continue
			}
			resolution := "no_strong_exact_instruction"
			if explicit {
				resolution = referenceDecision(text, url, stringsJSON(r.Refs), policy == GeneralLexicalPolicy)
			}
			status := "model_candidate"
			evidence := "ranked_lexical_temporal"
			if strings.HasPrefix(resolution, "direct_") {
				status = "deterministic"
				evidence = resolution
				counts["deterministic_pairs"]++
			} else {
				if explicit {
					evidence = "reference_mention"
				}
				counts["model_pairs"]++
			}
			if offers[a] == nil {
				offers[a] = map[string]any{}
			}
			entry := map[string]any{"status": status, "rank": h["rank"], "evidence": evidence}
			if policy == GeneralLexicalPolicy {
				entry["score"] = h["score"]
			}
			offers[a][task] = entry
			counts["eligible_pairs"]++
		}
	}
	continuations := map[string]continuationEvidence{}
	if policy == GeneralLexicalPolicy {
		continuations = continuationOffers(records, offers, tasks, rankMaps)
		if len(history) == 1 && len(history[0].Groups) > 0 {
			if e := priorTaskOffers(db, history[0], records, offers, tasks, rankMaps, continuations); e != nil {
				return nil, nil, e
			}
		}
		if len(history) == 1 {
			verifiedActionOffers(records, offers, tasks, history[0])
		}
		pruned["no_authorized_work_context"] += admitWork(records, offers, tasks, continuations)
		if len(history) == 1 && len(history[0].GenericPrevious) > 0 {
			genericAdjacent(history[0].GenericPrevious, records, offers, tasks, rankMaps, continuations)
		}
		boundGeneralOffers(offers)
		if len(history) == 1 && history[0].Active {
			var veto *regexp.Regexp
			if history[0].Veto != "" {
				veto, e = regexp.Compile(history[0].Veto)
				if e != nil {
					return nil, nil, fmt.Errorf("invalid active exclusion")
				}
			}
			activeOffers(records, offers, tasks, continuations, history[0].catalog, start, cutoff, veto)
		}
		if len(history) == 1 && history[0].DirectOnly {
			for alias, options := range offers {
				for _, option := range options {
					if option.(map[string]any)["status"] != "deterministic" {
						delete(offers, alias)
						break
					}
				}
			}
		}
		counts["eligible_pairs"], counts["model_pairs"], counts["deterministic_pairs"] = 0, 0, 0
		for _, byTask := range offers {
			for _, raw := range byTask {
				counts["eligible_pairs"]++
				if raw.(map[string]any)["status"] == "deterministic" {
					counts["deterministic_pairs"]++
				} else {
					counts["model_pairs"]++
				}
			}
		}
	}
	counts["eligible_unique_activities"] = len(offers)
	aliases := sortedKeys(offers)
	sort.Slice(aliases, func(i, j int) bool {
		x, y := records[aliases[i]], records[aliases[j]]
		if x.UTC != y.UTC {
			return x.UTC < y.UTC
		}
		return aliases[i] < aliases[j]
	})
	cases := []any{}
	for _, a := range aliases {
		r := records[a]
		taskmap := offers[a]
		remaining := []string{}
		for _, t := range sortedKeys(taskmap) {
			if taskmap[t].(map[string]any)["status"] == "model_candidate" {
				remaining = append(remaining, t)
			}
		}
		if len(remaining) == 0 {
			counts["fully_bypassed_activities"]++
			continue
		}
		terms := map[string]bool{}
		chunks := stringsJSON(r.Chunks)
		var snippets []string
		var partial bool
		if policy != GeneralLexicalPolicy {
			for _, task := range remaining {
				info := tasks[task].(map[string]any)
				for x := range allTokens(info["title"].(string)+" "+info["description_retrieval_only"].(string), 3) {
					terms[x] = true
				}
			}
			snippets, partial = salient(chunks, terms, 1250)
		} else {
			snippets, partial = instructionEvidence(chunks, instructionBudget)
			if len(snippets) == 0 {
				// Do not leave phantom model offers in the private trace.
				// Translation requires a case for every non-deterministic offer.
				for _, task := range remaining {
					delete(taskmap, task)
				}
				counts["eligible_pairs"] -= len(remaining)
				counts["model_pairs"] -= len(remaining)
				if len(taskmap) == 0 {
					delete(offers, a)
					counts["eligible_unique_activities"]--
				}
				pruned["no_relevant_excerpt_for_provider"]++
				continue
			}
		}
		prior := []any{}
		if c, ok := continuations[a]; ok && taskmap[c.task] != nil {
			prior = append(prior, map[string]any{"redacted_context": []string{c.previous}, "partial": true})
		}
		if policy != GeneralLexicalPolicy && (utf8.RuneCountInString(strings.Join(chunks, " ")) < 180 || continuation.MatchString(strings.Join(chunks, " ")) || russianContinuation(strings.Join(chunks, " "))) {
			previous := stringsJSON(r.Prior)
			if len(previous) > 2 {
				previous = previous[len(previous)-2:]
			}
			for _, prev := range previous {
				p, ok := records[prev]
				if !ok || p.Logical != r.Logical {
					continue
				}
				selected, pPartial := salient(stringsJSON(p.Chunks), terms, 420)
				if len(selected) > 0 && !synthetic.MatchString(strings.Join(selected, " ")) && !machine.MatchString(strings.Join(selected, " ")) {
					clean := []string{}
					for _, s := range selected {
						clean = append(clean, scrub(s))
					}
					prior = append(prior, map[string]any{"redacted_context": clean, "partial": pPartial || p.Partial != 0})
				}
			}
		}
		cleanSnippets := []string{}
		for _, s := range snippets {
			cleanSnippets = append(cleanSnippets, scrub(s))
		}
		repository, branch, sourceTitle := null(r.Repository), scrub(value(r.Branch)), scrub(value(r.Title))
		refs := stringsJSON(r.Refs)
		if policy == GeneralLexicalPolicy {
			// Ranking used this metadata already; it need not leave the host.
			repository, branch, sourceTitle, refs = nil, "", "", []string{}
		}
		cases = append(cases, map[string]any{"case_id": a, "task_options": remaining, "activity": map[string]any{"agent": r.Agent, "utc": r.UTC, "logical_session_alias": r.Logical, "native_status": r.Status, "native_turn_alias": null(r.Turn), "repository": repository, "branch": branch, "source_title": sourceTitle, "typed_refs": refs, "direct_user_segments": cleanSnippets, "preceding_user_context": prior, "partial": r.Partial != 0 || partial}})
		counts["provider_cases"]++
		if r.Partial != 0 || partial {
			counts["partial_provider_cases"]++
		}
		if len(prior) > 0 {
			counts["context_predecessor_cases"]++
		}
	}
	catalog := []any{}
	ids := map[string]string{}
	for _, task := range sortedKeys(tasks) {
		info := tasks[task].(map[string]any)
		url := info["canonical_url"].(string)
		ids[url] = task
		kind := "pull_request"
		if strings.Contains(url, "/issues/") {
			kind = "issue"
		}
		sanitize := scrub
		if policy == GeneralLexicalPolicy {
			sanitize = scrubGeneral
		}
		catalog = append(catalog, map[string]any{"id": task, "title": sanitize(info["title"].(string)), "url": url, "kind": kind, "description_excerpt": sanitize(truncateRunes(info["description_retrieval_only"].(string), 900)), "description_retrospective": true})
	}
	var graph graphData
	if e = readJSON(graphPath, &graph); e != nil {
		return nil, nil, e
	}
	relationships := []any{}
	for _, edge := range graph.Edges {
		f, fok := ids[edge.From]
		t, tok := ids[edge.To]
		if fok && tok && allowedEdge(edge.Kind) {
			relationships = append(relationships, map[string]any{"from_id": f, "to_id": t, "kind": edge.Kind, "retrospective_evidence_only": true})
		}
	}
	deterministic := []any{}
	for _, a := range aliases {
		for _, task := range sortedKeys(offers[a]) {
			entry := offers[a][task].(map[string]any)
			if entry["status"] == "deterministic" {
				deterministic = append(deterministic, map[string]any{"activity_alias": a, "task_id": task, "kind": entry["evidence"], "rank": entry["rank"]})
			}
		}
	}
	trace := map[string]any{"version": 4, "deterministic": deterministic, "offers": offers, "privacy_gate_exclusions": pruned, "counts": counts, "policy": "Fixed Nov17-Dec2 activity cohort; 200 retrieved candidates per task; exact instruction or task-relevant context; repository mismatch may pass with strong task evidence; synthetic/log-only content withheld; deterministic task pair omitted from model options"}
	if bounds := retr["policy"].(map[string]any)["activity_cohort_utc"].([]string); bounds[0] != frozenCohortStart || bounds[1] != frozenCutoff {
		trace["policy"] = "Caller-bounded activity cohort; 200 retrieved candidates per task; exact instruction or task-relevant context; repository mismatch may pass with strong task evidence; synthetic/log-only content withheld; deterministic task pair omitted from model options"
	}
	if policy == GeneralLexicalPolicy {
		trace["policy"] = GeneralLexicalPolicy
		trace["candidate_budget_per_activity"] = 4
	}
	catalog, relationships = batchMetadata(catalog, relationships, cases, offers)
	prompt := instruction
	if len(history) == 1 && history[0].Active {
		prompt += " Active project options are possibilities only. Decide each request independently. Earlier context does not imply task ownership. Abstain if uncertain."
	}
	return map[string]any{"version": 4, "task_catalog": catalog, "task_relationships": relationships, "cases": cases, "instruction": prompt}, trace, nil
}

// Keep deterministic references while bounding uncertain offers before the
// provider draft. Retrieval score is evidence, not a confirmation threshold.
func boundGeneralOffers(offers map[string]map[string]any) {
	for _, byTask := range offers {
		type candidate struct {
			id       string
			rank     int
			score    float64
			priority int
		}
		list := make([]candidate, 0, len(byTask))
		for id, raw := range byTask {
			v := raw.(map[string]any)
			if v["status"] == "deterministic" {
				continue
			}
			rank, _ := v["rank"].(int)
			score, _ := v["score"].(float64)
			priority := 0
			switch v["evidence"] {
			case "reference_mention":
				priority = 2
			case "verified_continuation":
				priority = 3
			case "adjacent_instruction":
				priority = 1
			}
			list = append(list, candidate{id, rank, score, priority})
		}
		sort.Slice(list, func(i, j int) bool {
			x, y := list[i], list[j]
			if x.priority != y.priority {
				return x.priority > y.priority
			}
			if x.score != y.score {
				return x.score > y.score
			}
			if x.rank != y.rank {
				return x.rank < y.rank
			}
			return x.id < y.id
		})
		for _, item := range list[min(4, len(list)):] {
			delete(byTask, item.id)
		}
	}
}
