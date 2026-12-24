package clockoli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMVPAndExperimentalAttributionCommandsStayDistinct(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	var out, diag bytes.Buffer
	if code := Run([]string{"help", "diagnostics"}, &out, &diag); code != 0 {
		t.Fatalf("help exited %d: %s", code, diag.String())
	}
	for _, command := range []string{
		"import --source", "enrich [--days", "match [--days", "report [--days", "candidates [--days", "explain --observation", "decide --observation",
		"attribution index", "attribution import", "attribution reconcile", "attribution preview", "attribution run", "attribution proposals", "attribution explain", "attribution pending", "attribution usage",
	} {
		if !strings.Contains(out.String(), "clockoli "+command) {
			t.Errorf("help omitted %s", command)
		}
	}
	for _, tc := range []struct {
		args   []string
		code   int
		output string
	}{
		{[]string{"report", "--db", filepath.Join(t.TempDir(), "private", "missing.db")}, 0, `"state":"uninitialized"`},
		{[]string{"attribution", "proposals", "--db", filepath.Join(t.TempDir(), "private", "missing.db")}, 0, `"state":"unavailable"`},
		{[]string{"import"}, 2, ""},
		{[]string{"attribution", "import"}, 2, ""},
		{[]string{"explain"}, 2, ""},
		{[]string{"attribution", "explain", "--destination", "scope"}, 2, ""},
		{[]string{"attribution", "preview"}, 0, `"state":"uninitialized"`},
		{[]string{"attribution", "reconcile", "--provider", "real"}, 2, ""},
		{[]string{"attribution", "run", "--allow-provider-context"}, 2, ""},
	} {
		out.Reset()
		diag.Reset()
		if code := Run(tc.args, &out, &diag); code != tc.code || !strings.Contains(out.String(), tc.output) {
			t.Errorf("%q: exit=%d stdout=%q stderr=%q", tc.args, code, out.String(), diag.String())
		}
	}
}

func TestAttributionReadDoesNotCreatePrivateStorage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "activity.db")
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"report", "--db", path}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), `"state":"uninitialized"`) {
		t.Fatalf("report without storage: exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("read created a private database directory")
	}
}

func TestAttributionBadArgumentsFailBeforeStorage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "activity.db")
	for _, command := range [][]string{
		{"match", "--days", "0", "--db", path},
		{"match", "--limit", "0", "--db", path},
		{"candidates", "--limit", "1001", "--db", path},
		{"candidates", "--after-ms", "125", "--db", path},
		{"candidates", "--after-id", "bad-handle", "--db", path},
		{"match", "--after-ms", "125", "--db", path},
		{"report", "--at", "not-a-time", "--db", path},
		{"explain", "--db", path},
		{"decide", "--observation", "opaque", "--action", "confirm", "--db", path},
	} {
		var stdout, stderr bytes.Buffer
		if code := Run(command, &stdout, &stderr); code != 2 {
			t.Fatalf("invalid command unexpectedly accepted: %q exit=%d", command[0], code)
		}
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("invalid command created a private database directory")
	}
}
