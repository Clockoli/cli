package clockolitime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const transportNonce = "0123456789abcdef0123456789abcdef"

func transportFixture(t *testing.T) (string, func()) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gen := filepath.Join(root, transportNonce)
	if err := os.MkdirAll(filepath.Join(gen, "times"), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, gen, "times/2026-08/tester.jsonl", encoded(sample())+"\n")
	writeSampleIndex(t, gen)
	seal := func() {
		t.Helper()
		files := map[string]string{}
		paths := []string{"times/2026-08/tester.jsonl", ".clockoli/tasks.json"}
		if _, err := os.Stat(filepath.Join(gen, ".clockoli/attribution-relationships.json")); err == nil {
			paths = append(paths, ".clockoli/attribution-relationships.json")
		}
		if _, err := os.Stat(filepath.Join(gen, ".clockoli/provisional-active-context.json")); err == nil {
			paths = append(paths, ".clockoli/provisional-active-context.json")
		}
		if _, err := os.Stat(filepath.Join(gen, "active/tester.json")); err == nil {
			paths = append(paths, "active/tester.json")
		}
		for _, p := range paths {
			b, err := os.ReadFile(filepath.Join(gen, filepath.FromSlash(p)))
			if err != nil {
				t.Fatal(err)
			}
			h := sha256.Sum256(b)
			files[p] = hex.EncodeToString(h[:])
		}
		m := map[string]any{"version": 1, "nonce": transportNonce, "repository": map[string]any{"id": 42, "branch": "clockoli/users/7", "headSha": strings.Repeat("a", 40), "storageLogin": "tester"}, "actors": []any{map[string]any{"kind": "human", "id": "github:123", "name": "tester"}}, "files": files}
		b, _ := json.Marshal(m)
		b = append(b, '\n')
		put(t, root, transportNonce+".manifest.json", string(b))
		h := sha256.Sum256(b)
		put(t, root, transportNonce+".complete.json", encoded(map[string]any{"version": 1, "nonce": transportNonce, "manifestSha256": hex.EncodeToString(h[:])})+"\n")
	}
	seal()
	return root, seal
}

func TestTransportComplete(t *testing.T) {
	root, _ := transportFixture(t)
	got, err := LoadTransport(root, transportNonce)
	if err != nil {
		t.Fatal(err)
	}
	if got.Repository.ID != 42 || got.Repository.Branch != "clockoli/users/7" || got.Repository.StorageLogin != "tester" || got.Snapshot.Completeness != Complete || len(got.Snapshot.Records) != 1 || got.Snapshot.Records[0].ActorID != "github:123" {
		t.Fatalf("unexpected result: %+v", got)
	}
}

func TestTransportSealedRelationshipMetadata(t *testing.T) {
	root, seal := transportFixture(t)
	path := filepath.Join(root, transportNonce, ".clockoli/attribution-relationships.json")
	const metadata = `{"version":1,"nodes":[],"edges":[]}` + "\n"
	if err := os.WriteFile(path, []byte(metadata), 0600); err != nil {
		t.Fatal(err)
	}
	seal()
	got, err := LoadTransport(root, transportNonce)
	if err != nil || string(got.RelationshipMetadata) != metadata {
		t.Fatalf("sealed metadata missing: %v", err)
	}
	if err := os.WriteFile(path, []byte(metadata+" "), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTransport(root, transportNonce); err == nil {
		t.Fatal("accepted altered relationship metadata")
	}
}

func TestTransportWithActiveRecord(t *testing.T) {
	root, seal := transportFixture(t)
	put(t, filepath.Join(root, transportNonce), "active/tester.json", encoded(runningSample())+"\n")
	seal()
	got, err := LoadTransport(root, transportNonce)
	if err != nil || len(got.Snapshot.Records) != 1 {
		t.Fatalf("active snapshot rejected: %v", err)
	}
}

func TestTransportKeepsSealedLocalAndRemoteTimersProvisional(t *testing.T) {
	root, seal := transportFixture(t)
	gen := filepath.Join(root, transportNonce)
	running := runningSample()
	put(t, gen, "active/tester.json", encoded(running)+"\n")
	put(t, gen, ".clockoli/provisional-active-context.json", encoded(map[string]any{
		"version": 1, "local": running, "remote": running,
	})+"\n")
	seal()
	got, err := LoadTransport(root, transportNonce)
	if err != nil || got.Provisional.Local == nil || got.Provisional.Remote == nil || len(got.Snapshot.Records) != 1 {
		t.Fatalf("running records must remain separate from completed time: %v", err)
	}
	if got.Provisional.Local.ID != got.Provisional.Remote.ID {
		t.Fatal("same running timer identity changed")
	}
	put(t, gen, ".clockoli/provisional-active-context.json", encoded(map[string]any{
		"version": 1, "local": running, "remote": nil,
	})+"\n")
	seal()
	if _, err := LoadTransport(root, transportNonce); err == nil {
		t.Fatal("accepted provisional remote context contradicting pinned active file")
	}
}

func TestTransportRejectsReplacementDuringDecode(t *testing.T) {
	root, _ := transportFixture(t)
	marker := filepath.Join(root, transportNonce+".complete.json")
	snapshotAfterRead = func(string) {
		original, _ := os.ReadFile(marker)
		_ = os.Remove(marker)
		_ = os.WriteFile(marker, original, 0600)
	}
	defer func() { snapshotAfterRead = nil }()
	if _, err := LoadTransport(root, transportNonce); err == nil {
		t.Fatal("accepted replaced completion marker")
	}
}

func TestTransportRejectMutations(t *testing.T) {
	cases := map[string]func(*testing.T, string, func()){
		"no marker": func(t *testing.T, r string, _ func()) { os.Remove(filepath.Join(r, transportNonce+".complete.json")) },
		"bad marker": func(t *testing.T, r string, _ func()) {
			put(t, r, transportNonce+".complete.json", `{"version":1,"nonce":"bad","manifestSha256":"bad"}`)
		},
		"marker extra": func(t *testing.T, r string, _ func()) {
			put(t, r, transportNonce+".complete.json", `{"version":1,"nonce":"`+transportNonce+`","manifestSha256":"bad","extra":1}`)
		},
		"manifest tamper": func(t *testing.T, r string, _ func()) {
			f := filepath.Join(r, transportNonce+".manifest.json")
			b, _ := os.ReadFile(f)
			os.WriteFile(f, append(b, ' '), 0600)
		},
		"data tamper": func(t *testing.T, r string, _ func()) {
			put(t, filepath.Join(r, transportNonce), "times/2026-08/tester.jsonl", encoded(sample())+" \n")
		},
		"extra file": func(t *testing.T, r string, _ func()) {
			put(t, filepath.Join(r, transportNonce), "times/2026-08/extra.jsonl", "secret")
		},
		"extra dir": func(t *testing.T, r string, _ func()) { os.Mkdir(filepath.Join(r, transportNonce, "other"), 0700) },
		"symlink data": func(t *testing.T, r string, _ func()) {
			p := filepath.Join(r, transportNonce, ".clockoli", "tasks.json")
			os.Remove(p)
			os.Symlink(filepath.Join(r, transportNonce+".manifest.json"), p)
		},
		"symlink generation": func(t *testing.T, r string, _ func()) {
			p := filepath.Join(r, transportNonce)
			os.Rename(p, p+"-old")
			os.Symlink(p+"-old", p)
		},
		"symlink marker": func(t *testing.T, r string, _ func()) {
			p := filepath.Join(r, transportNonce+".complete.json")
			os.Rename(p, p+"-old")
			os.Symlink(p+"-old", p)
		},
		"actor mismatch": func(t *testing.T, r string, seal func()) {
			p := filepath.Join(r, transportNonce, "times/2026-08/tester.jsonl")
			b, _ := os.ReadFile(p)
			os.WriteFile(p, []byte(strings.ReplaceAll(string(b), "github:123", "github:999")), 0600)
			seal()
		},
		"unsafe path": func(t *testing.T, r string, _ func()) {
			p := filepath.Join(r, transportNonce+".manifest.json")
			b, _ := os.ReadFile(p)
			os.WriteFile(p, []byte(strings.ReplaceAll(string(b), "times/2026-08/tester.jsonl", "../times/2026-08/tester.jsonl")), 0600)
			h, _ := os.ReadFile(p)
			sum := sha256.Sum256(h)
			put(t, r, transportNonce+".complete.json", encoded(map[string]any{"version": 1, "nonce": transportNonce, "manifestSha256": hex.EncodeToString(sum[:])})+"\n")
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			root, seal := transportFixture(t)
			mutate(t, root, seal)
			if _, err := LoadTransport(root, transportNonce); err == nil || strings.Contains(err.Error(), root) {
				t.Fatalf("accepted or leaked path: %v", err)
			}
		})
	}
	for _, nonce := range []string{"", "../0123456789abcdef0123456789abcdef", strings.ToUpper(transportNonce), strings.Repeat("f", 33)} {
		if _, err := LoadTransport(t.TempDir(), nonce); err == nil {
			t.Fatal("accepted nonce")
		}
	}
}

func TestTransportPrettyPrintedRunningTimer(t *testing.T) {
	root, seal := transportFixture(t)
	gen := filepath.Join(root, transportNonce)
	running := runningSample()
	b, err := json.MarshalIndent(running, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// The extension uses JSON.stringify(active, null, 2) plus a newline.
	pretty := string(b) + "\n"
	put(t, gen, "active/tester.json", pretty)
	put(t, gen, ".clockoli/provisional-active-context.json", encoded(map[string]any{"version": 1, "local": running, "remote": running})+"\n")
	seal()
	got, err := LoadTransport(root, transportNonce)
	if err != nil || got.Provisional.Local == nil || got.Provisional.Remote == nil || *got.Provisional.Local != *got.Provisional.Remote || len(got.Snapshot.Records) != 1 {
		t.Fatal("indented timer must stay provisional and separate from completed records")
	}
	for _, bad := range []string{string(b), pretty + pretty, pretty + "\n", pretty + "{}\n"} {
		put(t, gen, "active/tester.json", bad)
		seal()
		if _, err := LoadTransport(root, transportNonce); err == nil {
			t.Fatal("accepted invalid active document framing")
		}
	}
}

func TestOnlyVerifiedNewRunningIdentityExtendsCatalog(t *testing.T) {
	root, seal := transportFixture(t)
	gen := filepath.Join(root, transportNonce)
	run := runningSample()
	target := "https://github.com/acme/other/pull/882"
	run["work_item"] = map[string]any{"kind": "github_pr", "id": "url:" + target, "url": target, "title": "Other work"}
	put(t, gen, "active/tester.json", encoded(run)+"\n")
	for _, local := range []any{run, nil, runningSample()} {
		put(t, gen, ".clockoli/provisional-active-context.json", encoded(map[string]any{"version": 1, "local": local, "remote": run})+"\n")
		seal()
		got, err := LoadTransport(root, transportNonce)
		if err != nil || len(got.Snapshot.Records) != 1 {
			t.Fatalf("completed history changed %v", err)
		}
		task := got.Snapshot.PinnedTask()
		if local != nil && local.(map[string]any)["work_item"].(map[string]any)["url"] == target {
			if task == nil || task.URL != target || !task.EndUTC.IsZero() || !task.StartUTC.IsZero() || task.ID != "" || len(got.Snapshot.CatalogRecords()) != 2 {
				t.Fatal("missing verified catalog-only identity")
			}
		} else if task != nil {
			t.Fatal("unverified task became eligible")
		}
	}
}
