//go:build clockoli_real_eval

package attributionparity

import "testing"

func TestActiveScope(t *testing.T) {
	tasks := map[string]studyTask{"A": {URL: "https://example.test/owner/demo/issues/A"}, "B": {URL: "https://example.test/owner/demo/issues/B"}}
	m := map[string]string{}
	for _, v := range tasks {
		registerProject(m, v.URL)
	}
	seq := sampleTurns("Patch the encoder", "Run the tests", "now resume", "My personal project needs the same tests", "[Background process proc_123 done]", "[System: alert]")
	for i := range seq {
		got := projectActive(seq, i, tasks, m)
		if i < 3 && (len(got.Allowed) != 2 || got.Text == "") {
			t.Fatal("lexical admission returned")
		}
		if i >= 3 && (len(got.Allowed) != 0 || got.Text != "") {
			t.Fatal("privacy or origin failure")
		}
	}
	registerProject(m, "https://example.test/another/demo/issues/C")
	if len(projectActive(seq, 0, tasks, m).Allowed) != 0 {
		t.Fatal("repository name collision")
	}
}
