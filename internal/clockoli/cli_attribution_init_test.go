package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/Clockoli/cli/internal/testfs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestAttributionInitCreatesOnlyExplicitPrivateStore(t *testing.T) {
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	var out, diag bytes.Buffer
	if code := Run([]string{"attribution", "init", "--db", db}, &out, &diag); code != 0 {
		t.Fatalf("init failed: code=%d", code)
	}
	var result map[string]any
	if json.Unmarshal(out.Bytes(), &result) != nil || result["state"] != "initialized" {
		t.Fatal("init did not report a new store")
	}
	store, err := activitystore.OpenExisting(context.Background(), attributionOptions(db))
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	out.Reset()
	if code := Run([]string{"attribution", "init", "--db", db}, &out, &diag); code == 0 {
		t.Fatal("init overwrote existing storage")
	}
	shared := t.TempDir()
	if e := testfs.Chmod(shared, 0755); e != nil {
		t.Fatal(e)
	}
	if code := Run([]string{"attribution", "init", "--db", filepath.Join(shared, "activity.sqlite")}, &out, &diag); code == 0 {
		t.Fatal("init accepted non-private parent")
	}
}
