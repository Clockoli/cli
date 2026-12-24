package clockoli

import (
	"bytes"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAttributionDiscoverPrivateNativeManifest(t *testing.T) {
	root := filepath.Join(t.TempDir(), "codex")
	t.Setenv("CODEX_HOME", root)
	session := filepath.Join(root, "sessions", "2026", "12", "01", "native.jsonl")
	if err := os.MkdirAll(filepath.Dir(session), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session, []byte(`{"type":"session_meta"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(private, "native-sources.json")
	args := []string{"attribution", "discover", "--harness", "codex", "--output", manifest}
	var out, diag bytes.Buffer
	if code := Run(args, &out, &diag); code != 0 {
		t.Fatalf("discover: code=%d error=%s", code, diag.String())
	}
	if strings.Contains(out.String()+diag.String(), session) || strings.Contains(out.String()+diag.String(), root) {
		t.Fatal("original path leaked to report")
	}
	var report struct {
		State   string `json:"state"`
		Sources int    `json:"sources"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "complete" || report.Sources != 1 {
		t.Fatalf("unexpected report: %+v error=%v", report, err)
	}
	var paths []string
	data, err := os.ReadFile(manifest)
	canonical, canonicalErr := filepath.EvalSymlinks(session)
	if err != nil || canonicalErr != nil || json.Unmarshal(data, &paths) != nil || len(paths) != 1 || paths[0] != canonical {
		t.Fatal("private native source manifest incomplete")
	}
	if info, err := os.Stat(manifest); err != nil || privatefs.Perm(manifest, info) != 0600 {
		t.Fatal("source manifest not owner-only")
	}
	out.Reset()
	diag.Reset()
	if code := Run(args, &out, &diag); code == 0 {
		t.Fatal("existing manifest must not be overwritten")
	}
	if data2, err := os.ReadFile(manifest); err != nil || !bytes.Equal(data, data2) {
		t.Fatal("failed overwrite changed existing inventory")
	}
}
