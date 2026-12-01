package clockoli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestTimeImportRejectsInvalidSourceBeforeStorageCreation(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "private", "activity.sqlite")
	var out, errOut bytes.Buffer
	code := Run([]string{"import", "--source", filepath.Join(root, "absent.jsonl"), "--destination", "github:123", "--db", db}, &out, &errOut)
	if code != 1 || out.Len() != 0 {
		t.Fatalf("invalid source result: exit %d, output length %d", code, out.Len())
	}
	if _, err := os.Lstat(filepath.Dir(db)); !os.IsNotExist(err) {
		t.Fatal("invalid input initialized local storage")
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"import", "--source", filepath.Join(root, "absent.jsonl"), "--db", db}, &out, &errOut); code != 2 || out.Len() != 0 {
		t.Fatalf("missing destination accepted: exit %d", code)
	}
	if _, err := os.Lstat(filepath.Dir(db)); !os.IsNotExist(err) {
		t.Fatal("invalid arguments initialized local storage")
	}
}
