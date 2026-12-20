// Package attributioncorpus ports the frozen Python prepare_corrected corpus preparation.
// Historical source material is opened read-only; output is always a new private file.
package attributioncorpus

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/attributionprivacy"
	"github.com/dlclark/regexp2"
)

const omitted = "[sensitive content omitted]"
const regexpFailureMarker = "\x00regexp-engine-failure\x00"

type replacement struct{ kind, pattern string }

var sensitive = []replacement{
	{"private_key", `-----BEGIN [^-\n]*(?:PRIVATE|OPENSSH) KEY-----[\s\S]*?-----END [^-\n]*KEY-----`},
	{"provider_token", `(?i)\b(?:sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9_-]{15,}|github_pat_[A-Za-z0-9_-]{15,}|AKIA[0-9A-Z]{16})\b`},
	{"credential_assignment", `(?i)\b(?:password|secret|api[_ -]?key|access[_ -]?token|auth[_ -]?token|bearer|authorization|credential)\s*(?:[:=]|\s)\s*["']?(?!\[[a-z_]+ omitted\])[^\s"';,]{6,}`},
	{"credential_assignment", attributionprivacy.RussianPassword},
	{"email", `(?<!\w)[\w.+-]+@[\w.-]+\.[A-Za-z]{2,}`},
	{"private_path", `(?<!\w)(?:~/(?:[^\s,;:]+)|/(?:Users|home|private|var|opt|root)/[^\s,;:]+)`},
	{"handle", `(?<!\w)@[A-Za-z][\w.-]{2,}`},
	{"phone", `(?<![\w#./:_-])(?:\+\d[\d ()-]{8,}\d|\(\d{2,4}\)[ -]?\d{2,4}[ -]\d{3,4}|\d{3}[ -]\d{3}[ -]\d{4})(?![\w./:_-])`},
}

var sensitiveRegex = func() []*regexp2.Regexp {
	out := make([]*regexp2.Regexp, len(sensitive))
	for i, p := range sensitive {
		out[i] = pyRegex(p.pattern)
	}
	return out
}()

func pyRegex(pattern string) *regexp2.Regexp {
	r := regexp2.MustCompile(pattern, regexp2.None)
	r.MatchTimeout = 30 * time.Second
	return r
}

var (
	fenced         = pyRegex("```[\\s\\S]*?(?:```|$)")
	embedded       = pyRegex(`(?i)<(?:system|developer|instructions|context)[^>]*>[\s\S]*?</[^>]+>`)
	credentialURL  = pyRegex(`https?://[^/\s:@]+:[^@\s]+@[^\s]+`)
	inlinePattern  = pyRegex("`([^`\\n]{0,500})`")
	inlineSafe     = pyRegex(`^[\w\s{}\[\],:."'\-]+$`)
	inlineUnsafe   = pyRegex(`(?i)password|secret|token|credential|authorization|api.?key|\b[A-Fa-f0-9]{32,}\b|\b(?:sudo|curl|wget|ssh|export|rm|git|python|node|docker|kubectl)\b`)
	inlineOmit     = pyRegex(`(?i)[{};=$<>\\]|\b(?:sudo|curl|wget|ssh|export|rm -|git push)\b`)
	urlPattern     = pyRegex(`https?://[^\s]+`)
	canonical      = pyRegex(`(?i)^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/(?:issues|pull)/[1-9]\d*$`)
	canonicalFind  = pyRegex(`(?i)https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/(?:issues|pull)/[1-9]\d*`)
	commandLine    = pyRegex(`(?m)^\s*(?:\$|#|>)\s*(?:sudo|curl|wget|ssh|export|rm\s|git\s|npm\s|python\s|node\s|docker\s|kubectl\s)[^\n]*`)
	sourceLine     = pyRegex(`(?m)^\s*(?:import|from|const|let|var|function|class|SELECT|INSERT|UPDATE|CREATE)\b[^\n]{25,}`)
	control        = pyRegex(`[\x00-\x08\x0b\x0c\x0e-\x1f]`)
	omission       = pyRegex(`\[[^]]*omitted\]`)
	synthetic      = pyRegex(`(?i)^\s*(?:\[System:|#\s*AGENTS\.md\s+instructions|\[Your active task list was preserved across context compression|\[CONTEXT COMPACTION|\[ASYNC DELEGATION|\[STILL IN PROGRESS|\[OUT-OF-BAND USER MESSAGE)`)
	splitParagraph = pyRegex(`\n\s*\n|\n(?=\s*(?:#{1,5}\s|[-*]\s|\d+\.\s))`)
	splitSentence  = pyRegex(`(?<=[.!?。！？])\s+(?=[A-Za-zА-Яа-яЁё0-9])`)
	tokenPattern   = pyRegex(`[\w][\w-]{1,}`)
)

func matches(re *regexp2.Regexp, s string) bool {
	m, e := re.FindStringMatch(s)
	return e == nil && m != nil
}
func replace(re *regexp2.Regexp, s string, fn func(*regexp2.Match) string) (string, int) {
	n := 0
	out, e := re.ReplaceFunc(s, func(m regexp2.Match) string { n++; return fn(&m) }, 0, -1)
	if e != nil {
		return regexpFailureMarker, 0
	}
	return out, n
}
func constant(re *regexp2.Regexp, s, with string) (string, int) {
	return replace(re, s, func(*regexp2.Match) string { return with })
}
func split(re *regexp2.Regexp, s string) []string {
	var out []string
	offset := 0
	for m, e := re.FindStringMatch(s); e == nil && m != nil; m, e = re.FindNextMatch(m) {
		// regexp2 match indices are rune offsets, not byte offsets.
		start := byteOffset(s, m.Index)
		end := byteOffset(s, m.Index+m.Length)
		out = append(out, s[offset:start])
		offset = end
	}
	out = append(out, s[offset:])
	return out
}
func byteOffset(s string, n int) int {
	if n <= 0 {
		return 0
	}
	for i := range s {
		if n == 0 {
			return i
		}
		n--
	}
	return len(s)
}
func trimRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// Redact follows the Python replacement order; counters count regex substitutions.
func Redact(text string) (string, map[string]int) {
	counters := map[string]int{}
	step := func(kind string, re *regexp2.Regexp, with string) {
		var n int
		text, n = constant(re, text, with)
		counters[kind] += n
	}
	step("fenced_code", fenced, " [fenced code omitted] ")
	step("embedded_block", embedded, " [embedded block omitted] ")
	step("credential_url", credentialURL, " [credential URL omitted] ")
	for i, p := range sensitive {
		step(p.kind, sensitiveRegex[i], "["+p.kind+" omitted]")
	}
	text, _ = replace(inlinePattern, text, func(m *regexp2.Match) string {
		value := strings.TrimSpace(m.GroupByNumber(1).String())
		if value != "" && utf8.RuneCountInString(value) <= 120 && matches(inlineSafe, value) && !matches(inlineUnsafe, value) {
			return value
		}
		if value == "" || utf8.RuneCountInString(value) > 120 || strings.Contains(value, "\n") || matches(inlineOmit, value) {
			counters["inline_code_omitted"]++
			return "[inline code omitted]"
		}
		return value
	})
	text, _ = replace(urlPattern, text, func(m *regexp2.Match) string {
		u := strings.TrimRight(m.String(), ".,);")
		// Clipboard Markdown can wrap a URL as [url](url). The URL
		// matcher consumes both halves in one token. Only unwrap an
		// identical canonical destination, never a disguised link.
		if label, dest, ok := strings.Cut(u, "]("); ok && label == dest && strings.HasSuffix(strings.TrimRight(m.String(), ".,;"), ")") && matches(canonical, label) {
			return label
		}
		if matches(canonical, u) {
			return u
		}
		counters["other_url"]++
		return "[URL omitted]"
	})
	text, _ = constant(commandLine, text, "[command omitted]")
	text, _ = constant(sourceLine, text, "[source line omitted]")
	if strings.Contains(text, regexpFailureMarker) {
		counters["redaction_engine_error"]++
		return omitted, counters
	}
	text, _ = constant(control, text, " ")
	if strings.Contains(text, regexpFailureMarker) {
		counters["redaction_engine_error"]++
		return omitted, counters
	}
	return text, counters
}

// RedactSensitiveOnly keeps user-supplied code, logs, JSON and terminal output
// intact for conversation classification. It applies the same sensitive-value
// patterns as the canonical corpus without its content-omission rules.
func RedactSensitiveOnly(text string) (string, error) {
	step := func(re *regexp2.Regexp, replacement string) error {
		var err error
		text, err = re.Replace(text, replacement, 0, -1)
		return err
	}
	if err := step(credentialURL, "[credential URL omitted]"); err != nil {
		return "", err
	}
	for i, item := range sensitive {
		if err := step(sensitiveRegex[i], "["+item.kind+" omitted]"); err != nil {
			return "", err
		}
	}
	if err := step(control, " "); err != nil {
		return "", err
	}
	return text, nil
}

// Chunks mirrors paragraph/sentence splitting, word wrapping and head/tail truncation.
func Chunks(text string, maxChunks, limit int) ([]string, bool) {
	units := []string{}
	oversized := false
	for _, p := range split(splitParagraph, text) {
		for _, sentence := range split(splitSentence, p) {
			sentence = strings.Join(strings.Fields(sentence), " ")
			if sentence == "" {
				continue
			}
			current := []string{}
			length := 0
			for _, word := range strings.Fields(sentence) {
				n := utf8.RuneCountInString(word)
				if length+len(current)+n > limit && len(current) > 0 {
					units = append(units, strings.Join(current, " "))
					current = nil
					length = 0
				}
				if n > limit {
					word = "[oversized token omitted]"
					n = utf8.RuneCountInString(word)
					oversized = true
				}
				current = append(current, word)
				length += n
			}
			if len(current) > 0 {
				units = append(units, strings.Join(current, " "))
			}
		}
	}
	if len(units) <= maxChunks {
		return units, oversized
	}
	a := maxChunks * 2 / 3
	tail := maxChunks - a
	result := append([]string{}, units[:a]...)
	if tail > 0 {
		result = append(result, units[len(units)-tail:]...)
	}
	return result, true
}
func SafeMeta(s string, maxlen int) *string {
	if s == "" {
		return nil
	}
	clean, _ := Redact(s)
	clean = strings.Join(strings.Fields(clean), " ")
	if clean == "" || matches(omission, clean) {
		return nil
	}
	clean = trimRunes(clean, maxlen)
	return &clean
}

var stop = func() map[string]bool {
	m := map[string]bool{}
	for _, v := range strings.Fields("the and for with from into that this task issue pull request implement add fix update use using of to a an in on by at as is or it be do not") {
		m[v] = true
	}
	return m
}()

func Tokens(s string) map[string]bool {
	out := map[string]bool{}
	for m, e := tokenPattern.FindStringMatch(s); e == nil && m != nil; m, e = tokenPattern.FindNextMatch(m) {
		v := strings.ToLower(m.String())
		if !stop[v] && !regexp.MustCompile(`^[0-9]+$`).MatchString(v) {
			out[v] = true
		}
	}
	return out
}
func DigestAlias(key []byte, kind, value string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(kind + "\x00" + value))
	return kind + hex.EncodeToString(mac.Sum(nil))[:20]
}
func IdentityEvent(key []byte, agent, source, native string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.Join([]string{"event", agent, source, native}, "\x00")))
	return strings.ToUpper(agent[:1]) + hex.EncodeToString(mac.Sum(nil))[:24]
}
func typedRefs(s string) []string {
	set := map[string]bool{}
	for m, e := canonicalFind.FindStringMatch(s); e == nil && m != nil; m, e = canonicalFind.FindNextMatch(m) {
		set[m.String()] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	if len(out) > 24 {
		out = out[:24]
	}
	return out
}
