package clockoli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
