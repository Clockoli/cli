package clockoli

import (
	"bytes"
	"encoding/json"
	"github.com/gofrs/flock"
	"os"
	"path/filepath"
	"testing"
)

func TestGenericExplicitCLI(t *testing.T) {
	home, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	call := func(want int, args ...string) {
		t.Helper()
		out.Reset()
		got := Run(append([]string{"generic"}, args...), &out, &out)
		if got != want || bytes.Contains(out.Bytes(), []byte(home)) || bytes.Contains(out.Bytes(), []byte("private-prompt")) || got == 0 && !json.Valid(out.Bytes()) {
			t.Fatalf("unexpected exit or unsafe diagnostic (%d)", got)
		}
	}
	call(0, "list")
	call(2, "collect")
	state := filepath.Join(home, "review")
	grants := filepath.Join(home, "grants")
	collect := func(n int) { call(n, "collect", "--grants", grants, "--state", state) }
	write := func(p, b string) {
		t.Helper()
		if os.MkdirAll(filepath.Dir(p), 0700) != nil || os.WriteFile(p, []byte(b), 0600) != nil {
			t.Fatal("fixture")
		}
	}
	write(grants, "[]")
	collect(2)
	write(grants, `[{"provider":"codex"}]`)
	collect(1)
	write(filepath.Join(home, ".git", "config"), "[remote \"origin\"]\nurl = https://github.com/example/demo.git")
	root := filepath.Join(home, "kilo")
	message := filepath.Join(root, "tasks", "r", "ui_messages.json")
	write(message, `[{"ts":1776162400000,"type":"say","say":"text","text":"private-prompt"}]`)
	p, _ := json.Marshal(home)
	k, _ := json.Marshal(root)
	write(filepath.Join(root, "globalState.json"), `{"taskHistory":[{"id":"r","workspace":`+string(p)+`}]}`)
	write(grants, `[{"provider":"kilocode","project":`+string(p)+`,"root":`+string(k)+`}]`)
	collect(0)
	collect(0)
	if !bytes.Contains(out.Bytes(), []byte(`"Unchanged":1`)) {
		t.Fatal("restart")
	}
	call(1, "collect", "--grants", grants, "--state", home)
	call(1, "review", "--grants", grants, "--state", state, "--bridge", home, "--nonce", "private-prompt")
	l := flock.New(filepath.Join(state, "collector.lock"))
	if e := l.Lock(); e != nil {
		t.Fatal(e)
	}
	collect(1)
	if e = l.Unlock(); e != nil {
		t.Fatal(e)
	}
	write(message, "[")
	collect(1)
}
