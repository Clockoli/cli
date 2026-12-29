package attributionsource

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

func TestIdentityAndSanitization(t *testing.T) {
	key := []byte("synthetic-key")
	h := hmac.New(sha256.New, key)
	h.Write([]byte("event\x00codex\x00Cabc\x00line:7"))
	if got, want := eventID(key, "codex", "Cabc", "line:7"), "C"+hex.EncodeToString(h.Sum(nil))[:24]; got != want {
		t.Fatalf("event alias %q want %q", got, want)
	}
	h = hmac.New(sha256.New, key)
	h.Write([]byte("source\x00hermes\x00native"))
	if got, want := sourceID(key, "hermes", "native"), "H"+hex.EncodeToString(h.Sum(nil))[:24]; got != want {
		t.Fatalf("source alias %q want %q", got, want)
	}
	counts, redactions := map[string]int{}, map[string]int{}
	text, err := sanitized("Fix ```password=hidden``` email a@example.com by alice and https://github.com/Owner/Repo/pull/9", 480, counts, redactions)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "hidden") || strings.Contains(text, "example.com") || strings.Contains(text, "alice") || redactions["email"] != 1 || redactions["author"] != 1 {
		t.Fatalf("redaction contract violated: %q / %#v", text, redactions)
	}
	refsJSON, err := refs(text)
	if err != nil {
		t.Fatal(err)
	}
	if refsJSON != `["https://github.com/Owner/Repo/pull/9"]` {
		t.Fatalf("refs %q", refsJSON)
	}
	if got, err := sanitized("[CONTEXT COMPACTION] synthesized", 480, counts, redactions); err != nil || got != "" || counts["excluded_synthetic_preface"] != 1 {
		t.Fatalf("synthetic preface %q %v", got, err)
	}
	if stamp("2026-12-02T00:00:00Z") != "" || stamp("2026-12-01T23:59:59.999Z") == "" || stamp("2026-12-01T23:00:00-01:00") != "" {
		t.Fatal("exclusive UTC cutoff violated")
	}
}

func TestRussianPasswordSource(t *testing.T) {
	counts := map[string]int{}
	got, err := sanitized("Review layout, пароль Fake_Value_42 then continue", 480, map[string]int{}, counts)
	if err != nil || strings.Contains(got, "Fake_Value") || !strings.Contains(got, "then continue") || counts["credential"] != 1 {
		t.Fatal("password not safely removed at source")
	}
}

func stamp(v any) string { return stampBefore(v, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)) }
