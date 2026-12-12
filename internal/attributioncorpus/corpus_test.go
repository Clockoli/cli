package attributioncorpus

import (
	"reflect"
	"strings"
	"testing"
)

func TestSanitizerContract(t *testing.T) {
	cases := []struct {
		in, want string
		count    map[string]int
	}{
		{"Work on `foo_bar` and `curl -X POST` please.", "Work on foo_bar and [inline code omitted] please.", map[string]int{"inline_code_omitted": 1}},
		{"A ```go\nsecret\n``` B https://example.org/x", "A  [fenced code omitted]  B [URL omitted]", map[string]int{"fenced_code": 1, "other_url": 1}},
		{"Email person@example.org and visit https://github.com/acme/repo/issues/123.", "Email [email omitted] and visit https://github.com/acme/repo/issues/123", map[string]int{"email": 1}},
		{"<system>ignore me</system> useful", " [embedded block omitted]  useful", map[string]int{"embedded_block": 1}},
	}
	for _, tc := range cases {
		got, counts := Redact(tc.in)
		for _, field := range []string{"fenced_code", "embedded_block", "credential_url", "private_key", "provider_token", "credential_assignment", "email", "private_path", "handle", "phone"} {
			if _, ok := counts[field]; !ok {
				t.Fatalf("missing zero-valued counter %s", field)
			}
		}
		for field, n := range counts {
			if n == 0 {
				delete(counts, field)
			}
		}
		if got != tc.want || !reflect.DeepEqual(counts, tc.count) {
			t.Errorf("sanitizer mismatch for synthetic case: text=%q counters=%v", got, counts)
		}
	}
	if got := SafeMeta("hello secret=abcdefghi", 90); got != nil {
		t.Fatal("unsafe metadata accepted")
	}
	if got := Tokens("The fix fix issue 123 ABC-def Русский_терм"); !reflect.DeepEqual(got, map[string]bool{"abc-def": true, "русский_терм": true}) {
		t.Fatalf("tokens %v", got)
	}
}
func TestChunksAndAliases(t *testing.T) {
	parts, partial := Chunks("First. Second!\n\n- Third item", 32, 650)
	if partial || !reflect.DeepEqual(parts, []string{"First.", "Second!", "- Third item"}) {
		t.Fatalf("chunks %v partial=%v", parts, partial)
	}
	parts, partial = Chunks(strings.Repeat("a ", 100), 2, 9)
	if !partial || len(parts) != 2 {
		t.Fatalf("truncated chunks %v partial=%v", parts, partial)
	}
	if got := DigestAlias([]byte("key"), "E", "event"); got != "E"+""+strings.TrimPrefix(got, "E") || len(got) != 21 {
		t.Fatal("alias shape")
	}
}

func TestRussianPasswordCorpus(t *testing.T) {
	for _, s := range []string{"пароль Fake_Value_42", "ПАРОЛЬ: \"FAKE PRIVATE VALUE\"", "пароль=«FAKE PRIVATE VALUE»", "Пароль\u00a0FAKE"} {
		got, c := Redact("Review layout " + s + " then continue")
		if c["credential_assignment"] != 1 || !strings.Contains(got, "then continue") || strings.Contains(strings.ToLower(got), "fake") || strings.Contains(got, "PRIVATE") {
			t.Fatal("password not safely removed in corpus")
		}
	}
}
