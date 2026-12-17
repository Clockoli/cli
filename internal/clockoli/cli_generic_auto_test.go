package clockoli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	store "github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestGenericAuthorizedAutomaticGroup(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, err)
	for name, path := range map[string]string{"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": filepath.Join(home, "config"), "APPDATA": filepath.Join(home, "config"), "XDG_DATA_HOME": filepath.Join(home, "data"), "CODEX_HOME": filepath.Join(home, "codex"), "CLAUDE_CONFIG_DIR": filepath.Join(home, "claude"), "HERMES_HOME": filepath.Join(home, "hermes")} {
		t.Setenv(name, path)
	}
	consent, e := attributionConsentPath()
	gcheck(t, e)
	root := filepath.Dir(consent)
	gcheck(t, os.MkdirAll(filepath.Dir(root), 0700))
	ctx := t.Context()
	s, e := store.Open(ctx, store.Options{ConfigDir: root})
	gcheck(t, e)
	gcheck(t, s.Close())
	if g, e := collectConfigured(ctx, root); g != nil || e != nil {
		t.Fatal("ambient discovery")
	}
	config := filepath.Join(root, "generic-grants.json")
	grants := gInputs(t, home)
	a := genericAuthorization{"github:77:test", "fixture", "human", "github:81", "codex", grants}
	gfile(t, config, gjson(a))
	w := activityWindow{gtime().Add(-24 * time.Hour), gtime()}
	catalog := gCatalog()
	var last string
	for attempt := 0; attempt < 2; attempt++ {
		var collected, errors bytes.Buffer
		var g *genericPass
		if code := collectPass([]string{"collect"}, &collected, &errors, &g); code != 0 {
			t.Fatal(errors.String())
		}
		var collection collectionReport
		gcheck(t, json.Unmarshal(collected.Bytes(), &collection))
		if collection.Generic == nil || collection.Generic.Sources != 6 || bytes.Contains(collected.Bytes(), []byte(home)) {
			t.Fatal("aggregate collection collection")
		}
		if g == nil || g.stats.Sources != 6 || attempt == 1 && g.stats.Unchanged != 6 {
			t.Fatal("incremental discovery")
		}
		c, e := automaticSyncScopeForWindow(catalog, w)
		gcheck(t, e)
		c.provider = "test"
		c.testResponse = filepath.Join(home, "test-response")
		other := c.prepare
		other.ActorID = "other"
		if g.authorized(other) {
			t.Fatal("cross actor")
		}
		prep, key, e := g.prepare(ctx, catalog, w, &c)
		gcheck(t, e)
		raw, e := os.ReadFile(prep.Wire)
		gcheck(t, e)
		if bytes.Contains(raw, []byte("violet-private")) || bytes.Contains(raw, []byte("worker-control")) {
			t.Fatal("privacy")
		}
		cases, e := attributionprovider.ValidateBatchWire(raw)
		gcheck(t, e)
		if len(cases) == 0 {
			t.Fatal("semantic integration not exercised")
		}
		var results []attributionprovider.BatchDecision
		for _, item := range cases {
			results = append(results, attributionprovider.BatchDecision{ID: item.ID, SelectedTaskIDs: []string{}, Confidence: "abstain", ReasonCode: "insufficient"})
		}
		if attempt == 0 {
			gfile(t, c.testResponse, gjson(map[string]any{"results": results}))
		}
		if attempt == 1 {
			// A second provider execution would fail with this invalid fixture.
			gfile(t, c.testResponse, "{}")
		}
		var out, diag bytes.Buffer
		rc := runPreparedAttribution(c, prep, catalog.Snapshot, nil, key, true, &out, &diag, func() error { return g.verify(ctx) })
		var report dailyMatch
		if rc != 0 || json.Unmarshal(out.Bytes(), &report) != nil || report.Calls == nil || *report.Calls != 0 {
			t.Fatal(rc, out.String(), diag.String())
		}
		t.Log("semantic cases", len(cases), "published", report.Published)
		s, e := store.OpenExisting(ctx, attributionOptions(prep.DB))
		gcheck(t, e)
		scope := s.ScopedID("clockoli-time-scope", a.Destination, a.Login, a.ActorKind, a.ActorID)
		cal, e := projectScope(s, catalog, scope, w.Start, w.End)
		gcheck(t, e)
		gcheck(t, s.Close())
		var duration, tokens int64
		for _, op := range cal.Work {
			if op.Tokens != nil {
				tokens += *op.Tokens
			}
			if op.Duration != nil {
				duration += *op.Duration
			}
		}
		if duration <= 0 || tokens <= 0 || len(cal.Work) == 0 {
			t.Fatal("empty calendar", len(cal.Work), tokens, duration)
		}
		if attempt == 1 && last != gjson(cal.Work) {
			t.Fatal("unstable resources")
		}
		last = gjson(cal.Work)
		t.Log("projected", len(cal.Work), "operations", duration, "ms", tokens, "tokens")
		if attempt == 1 {
			gcheck(t, os.Remove(config))
			if g.verify(ctx) == nil {
				t.Fatal("revocation")
			}
			if fresh, e := collectConfigured(ctx, root); fresh != nil || e != nil {
				t.Fatal("retirement", e)
			}
			s, e = store.OpenExisting(ctx, attributionOptions(prep.DB))
			gcheck(t, e)
			cal, e = projectScope(s, catalog, scope, w.Start, w.End)
			gcheck(t, e)
			gcheck(t, s.Close())
			if len(cal.Work) != 0 {
				t.Fatal("revoked records visible")
			}
		}
	}
}
