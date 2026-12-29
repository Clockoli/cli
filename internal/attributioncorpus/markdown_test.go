package attributioncorpus

import (
	"strings"
	"testing"
)

func TestMarkdownTaskIdentity(t *testing.T) {
	u := "https://github.com/my-org/sample/pull/888"
	clean, _ := Redact("Please fix [" + u + "](" + u + ")")
	if refs := typedRefs(clean); len(refs) != 1 || refs[0] != u {
		t.Fatal("self-link lost")
	}
	for _, bad := range []string{"[" + u + "](https://example.org/bad)", "[" + u + "](" + u + "?auth=bad)", "[" + u + "](https://github.com/my-org/sample/issues/3)"} {
		clean, _ = Redact(bad)
		if strings.Contains(clean, u) || strings.Contains(clean, "auth=") {
			t.Fatal("unsafe or conflicting reference")
		}
	}
}
