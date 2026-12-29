// Package attributionprivacy shares redaction rules between the local indexes
// and the final, decoded provider request.
package attributionprivacy

import "regexp"

// RussianPassword also matches a whitespace separator without punctuation.
// Avoid ASCII word boundaries around Cyrillic. Consume a whole quoted value
// before the corpus is split into sentences or truncated.
const RussianPassword = `(?i)пароль["']?(?:[\s\p{Z}]*[:=][\s\p{Z}]*|[\s\p{Z}]+)(?:"[^"\n]*"?|'[^'\n]*'?|«[^»\n]*»?|[^\s\p{Z}]+)`

var password = regexp.MustCompile(RussianPassword)

func HasPassword(text string) bool { return password.MatchString(text) }
func RedactPassword(text string) string {
	return password.ReplaceAllString(text, "[credential omitted]")
}
