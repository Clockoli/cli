package attributionsource

import (
	"strings"
	"testing"
)

func TestInstructionAcrossNativeWrappers(t *testing.T) {
	for _, tc := range [][2]string{
		{"<environment_context>machine</environment_context>\n# Files mentioned by the user:\n## /tmp/PRIVATE\n## My request:\nInstall the result. <image name=\"PRIVATE\">bytes</image>", "Install the result."},
		{"# Files pasted by the user:\n## \"# Delta repair\": /private/notes\n## My request:\nKeep changes local.", "# Delta repair Keep changes local."},
		{`[{"type":"text","text":"First step."},{"type":"tool_result","content":"PRIVATE"},{"type":"text","text":"Last step."}]`, "First step. Last step."},
		{"One. <system-reminder><context>PRIVATE</context>More.</system-reminder> Two.", "One. Two."},
		{"Fix it.\n<attachment>secret</attachment>\nDeploy it.", "Fix it. Deploy it."},
	} {
		if got := strings.Join(strings.Fields(Instruction(tc[0])), " "); got != tc[1] {
			t.Error(got)
		}
	}
	tail := strings.Repeat("requirements ", 255) + "Verify publication."
	if x, e := RequestExcerpt(tail); e != nil || x != tail {
		t.Fatal("local segment truncated")
	}
}
