package attributioncorpus

import "testing"

func TestActionsOnlyLink(t *testing.T) {
	const u = "https://github.com/acme/build/actions/runs/51"
	for _, s := range []string{u, "[" + u + "](" + u + ")\n"} {
		if actionLink(s) != u {
			t.Fatal("lost run")
		}
	}
	for _, s := range []string{u + "?key=private", "log: " + u, "[" + u + "](" + u + "/job/2)", u + " " + u, u + "/../issues", u + "#other"} {
		if actionLink(s) != "" {
			t.Fatal("unexpected URL admitted")
		}
	}
}
