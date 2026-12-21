package clockolitime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/privatefs"
)

func TestPruneBridgeExportsPreservesCurrentPendingAndCalendar(t *testing.T) {
	parent, _ := transportFixture(t)
	privateParent := filepath.Join(parent, "owner-private")
	if err := privatefs.Mkdir(privateParent, 0700); err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(privateParent, "bridge")
	if err := privatefs.Mkdir(bridge, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	create := func(i int, age time.Duration) string {
		t.Helper()
		nonce := fmt.Sprintf("%032x", i)
		source := filepath.Join(parent, transportNonce)
		for _, item := range []string{"times/2026-08/tester.jsonl", ".clockoli/tasks.json"} {
			b, err := os.ReadFile(filepath.Join(source, item))
			if err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(bridge, nonce), item, string(b))
		}
		original, err := os.ReadFile(filepath.Join(parent, transportNonce+".manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var manifest transportManifest
		if err := json.Unmarshal(original, &manifest); err != nil {
			t.Fatal(err)
		}
		manifest.Nonce = nonce
		if i == 5 {
			manifest.Repository.ID++
		}
		raw := []byte(encoded(manifest) + "\n")
		put(t, bridge, nonce+".manifest.json", string(raw))
		digest := sha256.Sum256(raw)
		marker := nonce + ".complete.json"
		put(t, bridge, marker, encoded(transportMarker{Version: 1, Nonce: nonce, ManifestSHA256: hex.EncodeToString(digest[:])})+"\n")
		if err := os.Chtimes(filepath.Join(bridge, marker), now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
		return nonce
	}

	current := create(1, 2*time.Hour)
	pending := create(2, 3*time.Hour)
	untouched := create(3, 4*time.Hour)
	put(t, filepath.Join(bridge, untouched), "private-extra", "not in manifest")
	expired := create(4, 50*time.Hour)
	otherRepository := create(5, 50*time.Hour)
	var newer []string
	for i := 0; i < bridgeExportsKept+3; i++ {
		newer = append(newer, create(20+i, (time.Duration(i)+20)*time.Minute))
	}
	request := encoded(map[string]any{"version": 1, "nonce": pending}) + "\n"
	put(t, bridge, "request.json", request)
	put(t, bridge, CalendarFile, "calendar")
	put(t, bridge, "task-work.status.json", "health")
	put(t, bridge, "deadbeefdeadbeefdeadbeefdeadbeef.manifest.json", "partial browser write")
	transport, err := LoadTransport(bridge, current)
	if err != nil {
		t.Fatal(err)
	}
	if err := PruneBridgeExports(transport, now); err != nil {
		t.Fatal(err)
	}
	for _, nonce := range append([]string{expired}, newer[bridgeExportsKept:]...) {
		for _, suffix := range []string{"", ".manifest.json", ".complete.json"} {
			if _, err := os.Lstat(filepath.Join(bridge, nonce+suffix)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("old generation not retired: %s %v", nonce+suffix, err)
			}
		}
	}
	for _, nonce := range append([]string{current, pending, otherRepository}, newer[:bridgeExportsKept]...) {
		if _, err := LoadTransport(bridge, nonce); err != nil {
			t.Fatalf("usable generation was changed: %v", err)
		}
	}
	for name, want := range map[string]string{"request.json": request, CalendarFile: "calendar", "task-work.status.json": "health",
		"deadbeefdeadbeefdeadbeefdeadbeef.manifest.json": "partial browser write", filepath.Join(untouched, "private-extra"): "not in manifest"} {
		if got, err := os.ReadFile(filepath.Join(bridge, name)); err != nil || string(got) != want {
			t.Fatalf("protected bridge file %s changed: %v", name, err)
		}
	}

	if err := PruneBridgeExports(transport, now.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, nonce := range newer[:bridgeExportsMinKept] {
		if _, err := LoadTransport(bridge, nonce); err != nil {
			t.Fatalf("minimum retained exports lost: %v", err)
		}
	}
	if _, err := LoadTransport(bridge, otherRepository); err != nil {
		t.Fatalf("removed export of another repository: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(bridge, newer[bridgeExportsMinKept])); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old snapshot beyond minimum survived TTL: %v", err)
	}
}
