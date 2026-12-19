package strategyd

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	browser    = regexp.MustCompile(`(?s)^<in-app-browser-context\b[^>]*>.*?</in-app-browser-context>\s*## My request:\s*`)
	ansi       = regexp.MustCompile("\x1b" + `\[[0-9;]*m`)
	stamp      = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,9}Z`)
	lines      = regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z `)
	logPattern = regexp.MustCompile(`(?m)\bTID\s+PRIO?\s+USER|\b\d+ (?:be|rt)/\d+\s+|(?:^|\s)Traceback \(most recent call last\):|#[0-9]+ \[private_path omitted\]: |HTTP/\d\.\d" \d{3}|##\[group\]|(?:^|\s)\[WebServer\] `)
	words      = regexp.MustCompile(`\S+`)
	local      = regexp.MustCompile(`local-[a-f0-9]{16,}`)
)

func Clean(s string) string { return local.ReplaceAllString(s, "[session]") }
func Normalize(text, agent, raw string) string {
	if agent == "codex" {
		if b := browser.ReplaceAllString(text, ""); strings.TrimSpace(b) != "" {
			text = b
		}
	}
	rows := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for i := 0; i < len(rows); {
		j := i + 1
		for j < len(rows) && rows[j] == rows[i] {
			j++
		}
		if n := j - i; n >= 3 {
			line := strings.Join(strings.Fields(rows[i]), " ")
			if utf8.RuneCountInString(line) >= 16 {
				text = strings.Replace(text, strings.Repeat(line+" ", n-1)+line, fmt.Sprintf("%s [×%d lines]", line, n), 1)
			}
		}
		i = j
	}
	var marks [][]int
	for _, m := range stamp.FindAllStringIndex(text, -1) {
		if (m[0] == 0 || strings.TrimSpace(text[m[0]-1:m[0]]) == "") && m[1] < len(text) && strings.TrimSpace(text[m[1]:m[1]+1]) == "" {
			marks = append(marks, m)
		}
	}
	if len(marks) >= 3 && (raw == "" || len(lines.FindAllStringIndex(raw, 3)) >= 3) {
		var b strings.Builder
		b.WriteString(text[:marks[0][1]])
		prev := ""
		for i, m := range marks[1:] {
			line := text[marks[i][1]:m[0]]
			if line == prev && utf8.RuneCountInString(line) > 10 {
				b.WriteString(" [repeat] ")
			} else {
				b.WriteString(line)
			}
			prev = line
		}
		b.WriteString(text[marks[len(marks)-1][0]:])
		text = b.String()
	}
	text = ansi.ReplaceAllString(text, "")
	if !logPattern.MatchString(text) {
		return text
	}
	w := words.FindAllStringIndex(text, -1)
	index := map[string]int{}
	last := 0
	var out strings.Builder
	span := func(i, n int) string { return text[w[i][0]:w[i+n-1][1]] }
	for i := 0; i+8 <= len(w); i++ {
		key := span(i, 8)
		prev, ok := index[key]
		if !ok {
			index[key] = i
			continue
		}
		if prev+8 > i {
			continue
		}
		n := 8
		for i+n < len(w) && prev+n < i && span(prev+n, 1) == span(i+n, 1) {
			n++
		}
		if len(span(i, n)) >= 256 && span(i, n) == span(prev, n) {
			out.WriteString(text[last:w[i][0]])
			fmt.Fprintf(&out, "[repeated output from word %d, %d words]", prev+1, n)
			last = w[i+n-1][1]
			i += n - 1
		}
	}
	return out.String() + text[last:]
}

func Wrapper(raw string) bool {
	s := strings.TrimSpace(raw)
	for _, tag := range []string{"environment_context", "turn_aborted", "recommended_plugins", "user_action"} {
		if strings.HasPrefix(s, "<"+tag+">") && strings.HasSuffix(s, "</"+tag+">") {
			return tag != "user_action" || strings.Contains(s, "<action>review</action>") && strings.Contains(s, "<results>")
		}
	}
	return false
}

// HostEnvelope recognizes complete reserved host messages observed in native
// user-role streams. It does not inspect the content of a human instruction
// for logs, code, JSON or relevance to a task.
func HostEnvelope(agent, text string) bool {
	text = strings.TrimSpace(text)
	if agent == "codex" {
		return Wrapper(text) || strings.HasPrefix(text, "# AGENTS.md instructions for ") ||
			strings.HasPrefix(text, "<recommended_plugins>") && strings.HasSuffix(text, "</recommended_plugins>")
	}
	return agent == "hermes" && strings.HasPrefix(text, "[System: Your previous response contained only")
}
