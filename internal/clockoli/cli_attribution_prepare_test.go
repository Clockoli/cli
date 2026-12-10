package clockoli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPortPrepareRejectsUnsealedHermesStateBeforeOutput(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state.sqlite")
	for _, name := range []string{state, state + "-wal"} {
		if err := os.WriteFile(name, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "map.json"), []byte(`{"H1":{"agent":"hermes","native_session_id":"synthetic"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "prepared")
	args := []string{"attribution", "port-prepare", "--source-map", filepath.Join(dir, "map.json"), "--identity-key", filepath.Join(dir, "key"), "--alias-key", filepath.Join(dir, "alias"), "--hermes-state", state, "--manifest", filepath.Join(dir, "manifest"), "--graph", filepath.Join(dir, "graph"), "--output", out}
	var stdout, stderr bytes.Buffer
	if code := Run(args, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "sealed Hermes snapshot") {
		t.Fatalf("unsealed state not rejected first: code=%d stderr=%q", code, stderr.String())
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("unsealed state created an output")
	}
}
