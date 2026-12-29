package attributionsource

import (
	"path/filepath"
	"strings"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

// Keep classification local to a native invocation. A human can paste the
// very same prompt into a development thread. Never infer automation from
// the project name, subject matter, or authorship of the text.
type codexInvocation struct {
	automated, ide, exec bool
}

func (i *codexInvocation) observe(meta map[string]any) {
	origin, _ := meta["originator"].(string)
	source, _ := meta["source"].(string)
	thread, _ := meta["thread_source"].(string)
	cwd, _ := meta["cwd"].(string)
	if thread != "user" && source == "vscode" && origin == "air-plugin:phpstorm" {
		i.ide = true
	}
	if source != "exec" && origin != "codex_exec" && origin != "codex-exec" {
		return
	}
	i.exec = true
	// The provider uses os.MkdirTemp(base,"clockoli-attribution-").
	// The evaluation runner works under its dedicated replay directory.
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(cwd)), "/") {
		suffix, ok := strings.CutPrefix(part, "clockoli-attribution-")
		if (ok && suffix != "" && strings.Trim(suffix, "0123456789") == "") || part == "clockoli-automatic-replay" {
			i.automated = true
		}
	}
}

func (i codexInvocation) exclusion(index int, requests []request) string {
	text, _ := requests[index].text.(string)
	// An older exec trace may lack cwd. Require the protocol envelope
	// as well as the non-interactive launcher, never just its opening line.
	if i.automated || (i.exec && strings.HasPrefix(text, attributionprovider.BatchPreamble)) {
		return "excluded_clockoli_invocation"
	}
	if i.ide {
		text = strings.TrimSpace(text)
		if strings.HasPrefix(text, "context: renderer=air.sessionNotes.") {
			return "excluded_ide_context"
		}
		if strings.HasPrefix(text, "Write a Git commit message for the supplied changes.") {
			prefaced := false
			for _, r := range requests[:index] {
				preface, _ := r.text.(string)
				preface = strings.TrimSpace(preface)
				switch {
				case strings.HasPrefix(preface, "# AGENTS.md instructions") ||
					strings.HasPrefix(preface, "<environment_context>") && strings.HasSuffix(preface, "</environment_context>"):
					prefaced = true
				case strings.HasPrefix(preface, "context: renderer=air.sessionNotes."):
					continue
				default:
					// An ordinary preceding request makes this a follow-up.
					return ""
				}
			}
			if prefaced {
				return "excluded_ide_commit_template"
			}
		}
	}
	return ""
}

// InvocationMask applies the same late-metadata exclusions as the FTS builder.
func InvocationMask(metadata []map[string]any, texts []string) []bool {
	var inv codexInvocation
	for _, m := range metadata {
		inv.observe(m)
	}
	req := make([]request, len(texts))
	for i, text := range texts {
		req[i].text = text
	}
	mask := make([]bool, len(req))
	for i := range texts {
		mask[i] = inv.exclusion(i, req) != ""
	}
	return mask
}
