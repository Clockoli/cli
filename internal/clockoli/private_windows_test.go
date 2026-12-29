package clockoli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/testfs"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "exec" && filepath.Base(os.Args[0]) == "synthetic-codex.exe" {
		d := filepath.Dir(os.Args[0])
		b, e := io.ReadAll(os.Stdin)
		if e != nil || os.WriteFile(filepath.Join(d, "args"), []byte(strings.Join(os.Args[1:], "\n")+"\n"), 0600) != nil || os.WriteFile(filepath.Join(d, "stdin"), b, 0600) != nil {
			os.Exit(2)
		}
		fmt.Println(`{"type":"thread.started"}
{"type":"turn.started"}
{"type":"item.completed","item":{"type":"agent_message","text":"{\"selections\":[],\"decision\":\"no_task\"}"}}
{"type":"turn.completed","usage":{"input_tokens":23,"output_tokens":7}}`)
		os.Exit(0)
	}
	os.Exit(testfs.Run(m))
}
