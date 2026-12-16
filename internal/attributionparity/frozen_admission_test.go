//go:build clockoli_real_eval && !windows

package attributionparity

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Explain base pair admission after a frozen run. Never supply this output to
// ranking. The actual trace is authoritative for continuation and final offers.
func TestExplainFrozenPairs(t *testing.T) {
	root := os.Getenv("FROZEN_EXPLAIN")
	if root == "" {
		t.Skip("private replay required")
	}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir, err := filepath.EvalSymlinks(root)
	check(err)
	info, err := os.Stat(root)
	check(err)
	if dir != root || !filepath.IsAbs(dir) || info.Mode().Perm()&0077 != 0 {
		t.Fatal("private directory required")
	}
	files, e := filepath.Glob(filepath.Join(root, "run????", "port", "batch", "retrieval-frozen-v2.json"))
	check(e)
	for _, file := range files {
		db, e := sql.Open("sqlite", "file:"+filepath.Join(filepath.Dir(filepath.Dir(file)), "activity.sqlite")+"?mode=ro&immutable=1")
		check(e)
		records, e := readActivities(db, false)
		check(db.Close())
		check(e)
		raw, e := os.ReadFile(file)
		check(e)
		var doc struct {
			Tasks map[string]struct {
				URL    string              `json:"canonical_url"`
				Title  string              `json:"title"`
				Offers map[string][]string `json:"offers"`
				Ranked []struct {
					Alias    string `json:"activity_alias"`
					Repo     bool   `json:"repository_hint"`
					Branch   bool   `json:"branch_hint"`
					Explicit bool   `json:"explicit_reference"`
					Lex      *int   `json:"lexical_seed_rank"`
					Terms    int    `json:"term_overlap"`
					Titles   int    `json:"title_overlap"`
				} `json:"ranked_all"`
			} `json:"tasks"`
		}
		check(json.Unmarshal(raw, &doc))
		reasons := map[string]map[string]string{}
		for task, item := range doc.Tasks {
			top := map[string]bool{}
			for _, id := range item.Offers["200"] {
				top[id] = true
			}
			project := ""
			if parts := strings.Split(item.URL, "/"); len(parts) >= 5 {
				project = strings.TrimSuffix(strings.ToLower(parts[4]), "-issues")
			}
			for _, h := range item.Ranked {
				if !top[h.Alias] {
					continue
				}
				row := records[h.Alias]
				text := strings.Join(stringsJSON(row.Chunks), " ")
				meta := h.Repo || h.Branch
				title := intersection(allTokens(item.Title, 4), allTokens(text, 2)) >= 2
				mention := project != "" && strings.Contains(strings.ToLower(text), project)
				related := h.Explicit || meta && h.Terms >= 1 || title && (mention || h.Titles >= 2) && h.Terms >= 3 ||
					h.Lex != nil && h.Terms >= 3 && intersection(words(wireLink.ReplaceAllString(item.Title, "")), words(wireLink.ReplaceAllString(text, ""))) >= 3
				reason := ""
				switch {
				case row.Agent == "codex" && (row.Status == "incomplete" || row.Status == "aborted" || row.Status == "conflict"):
					reason = "unfinished"
				case generatedContext.MatchString(text) || generalMachine.MatchString(text) || strings.HasPrefix(strings.TrimSpace(text), "<send_user_message_question_reply>"):
					reason = "wrapper"
				case strings.Trim(text, " \n\t") == "" || text == "[fenced code omitted]" || text == "[inline code omitted]" || text == "[diff truncated]":
					reason = "redaction"
				case related:
					offer := map[string]any{"status": "model_candidate", "evidence": "ranked_lexical_temporal"}
					if h.Explicit {
						offer["evidence"] = "reference_mention"
						if strings.HasPrefix(referenceDecision(text, item.URL, stringsJSON(row.Refs), true), "direct_") {
							offer["status"] = "deterministic"
						}
					}
					reason = "base_eligible"
					if !workCandidate(row, map[string]any{"canonical_url": item.URL, "title": item.Title}, offer) {
						reason = "privacy"
					}
				default:
					continue // no independent lexical or reference support
				}
				if reasons[h.Alias] == nil {
					reasons[h.Alias] = map[string]string{}
				}
				reasons[h.Alias][task] = reason
			}
		}
		out, e := json.Marshal(reasons)
		check(e)
		dest := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(file))), "admission.json")
		f, e := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		check(e)
		_, e = f.Write(out)
		check(e)
		check(f.Close())
	}
}
