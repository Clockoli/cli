package strategyd

import (
	"encoding/json"
	"regexp"
	"unicode/utf8"
)

// SafeForTransmission refuses an entire unsafe packet. It does not change
// candidate ranking, filter turns, or authorize sending private material.
// This check intentionally differs from canonical corpus projection: that
// projection also masks technical numbers and ordinary phrases. The live CLI
// separately requires approval of the exact request hash before transmission.
var transmissionSensitive = regexp.MustCompile(`(?i)-----BEGIN [^-\n]*(?:PRIVATE|OPENSSH) KEY-----|\b(?:sk-[a-z0-9_-]{12,}|gh[pousr]_[a-z0-9_-]{15,}|github_pat_[a-z0-9_-]{15,}|AKIA[0-9A-Z]{16})\b|https?://[^/\s:@]+:[^@\s]+@[^\s]+|\b(?:password|secret|api[_ -]?key|access[_ -]?token|auth[_ -]?token|credential)\s*[:=]\s*[^\s"'[,;]{6,}|\bBearer\s+[A-Za-z0-9._~-]{12,}|[\w.+-]+@[\w.-]+\.[A-Za-z]{2,}|(?:~|/Users|/home|/private|/var|/opt|/root)/[^\s,;:]+|\+\d[\d ()-]{8,}\d|\(\d{2,4}\)[ -]?\d{2,4}[ -]\d{3,4}`)

func safeText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if r < 0x20 && r != '\n' && r != '\t' && r != '\r' {
			return false
		}
	}
	return !transmissionSensitive.MatchString(text)
}

func (p Packet) SafeForTransmission() bool {
	safe := safeText
	var tasks map[string]Task
	if json.Unmarshal(p.Tasks, &tasks) != nil {
		return false
	}
	for _, t := range tasks {
		if !safe(t.Title) || !safe(t.Description) {
			return false
		}
	}
	for _, s := range p.Sessions {
		for _, title := range s.Titles {
			if !safe(title) {
				return false
			}
		}
		for _, turns := range [][]Turn{s.Context, s.Evaluate} {
			for _, t := range turns {
				if !safe(t.Text) {
					return false
				}
			}
		}
	}
	return true
}
