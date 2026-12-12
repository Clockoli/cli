package clockoli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexPassesSkipDelegationAndStopAtFirstProviderBatch(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	p := &automaticProgress{root: root, fingerprints: map[string]string{}}
	eligible := map[string]bool{}
	for i := 0; i < 4; i++ {
		path := filepath.Join(root, fmt.Sprintf("file%d", i))
		parent := ""
		if i == 0 {
			parent = `,"parent_thread_id":"synthetic-parent"`
		}
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"type":"session_meta","timestamp":"2026-12-10T10:00:00Z","payload":{"id":"synthetic-%d"%s}}`+"\n", i, parent)), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(10000-int64(i), 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		eligible["codex\x00"+path] = true
		p.fingerprints["codex\x00"+path] = "synthetic"
	}
	var out bytes.Buffer
	attempts := 0
	code := automaticCodexPasses(&out, eligible, p, 0, func(key string, deferred int, w io.Writer) int {
		attempts++
		if !strings.HasSuffix(key, fmt.Sprintf("file%d", attempts)) || deferred != 4-attempts {
			t.Fatalf("attempt=%d deferred=%d", attempts, deferred)
		}
		if attempts == 1 {
			return automaticIdleDeferredSyncReport(w, deferred, "sources_deferred_retryable")
		}
		fmt.Fprint(w, `{"state":"partial","reason":"sources_deferred_retryable","provider_calls":1,"provider_cases":1,"published_decisions":1,"deferred_sources":2}`)
		return 1
	})
	if code != 1 || attempts != 2 || !strings.Contains(out.String(), `"provider_calls":1`) {
		t.Fatalf("attempts=%d code=%d output=%s", attempts, code, out.String())
	}
}
