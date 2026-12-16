package clockoli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
	"github.com/stretchr/testify/require"
)

func TestGenericClockoliCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FACTORY_DIR", dir)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sessions"), 0700))
	p := filepath.Join(dir, "sessions", "personal-secret.jsonl")
	require.NoError(t, os.WriteFile(p, []byte("{\"sessionId\":\"private\",\"role\":\"user\",\"text\":\"hidden\",\"timestamp\":300}\n"), 0600))
	var out, diag bytes.Buffer
	run := func(args ...string) int {
		out.Reset()
		diag.Reset()
		return Run(append([]string{"scan-generic"}, args...), &out, &diag)
	}
	require.Equal(t, 0, run("--list"))
	var names []string
	require.NoError(t, json.Unmarshal(out.Bytes(), &names))
	require.Len(t, names, 22)
	require.Equal(t, 0, run("--harness", "droid", "--since", "1970-01-01T00:05:00Z"))
	require.Empty(t, diag.String())
	require.JSONEq(t, `[{"agent":"droid","sources":1,"events":1,"instructions":1,"usage_records":0,"undated":0,"partial":false}]`, out.String())
	require.Equal(t, 2, run())
	require.Equal(t, 2, run("--harness", "private"))
	require.NotContains(t, diag.String(), "private")
	require.Equal(t, 2, run("--list", "--harness", "all"))
	require.Equal(t, 2, run("--harness", "droid", "--since", "private"))
	require.NotContains(t, diag.String(), "private")
	require.NoError(t, os.WriteFile(p, []byte("secret invalid data\n"), 0600))
	require.Equal(t, 1, run("--harness", "droid"))
	var reports []ai.GenericReport
	require.NoError(t, json.Unmarshal(out.Bytes(), &reports))
	require.True(t, reports[0].Partial)
	require.NotContains(t, diag.String()+out.String(), "secret")
}
