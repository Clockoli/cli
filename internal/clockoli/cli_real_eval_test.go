//go:build clockoli_real_eval && !windows

package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

// Private replay only. Use staged copies in a new owner-only directory.
// No label path, external provider, live bridge or preloaded decisions.
func TestFrozenAttribution(t *testing.T) {
	in, root := os.Getenv("FROZEN_INPUT"), os.Getenv("FROZEN_OUTPUT")
	if in == "" && root == "" {
		t.Skip("local snapshot required")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{in, filepath.Dir(root)} {
		resolved, err := filepath.EvalSymlinks(dir)
		check(err)
		info, err := os.Stat(dir)
		check(err)
		if !filepath.IsAbs(dir) || resolved != dir || info.Mode().Perm()&0077 != 0 {
			t.Fatal("require canonical private directories")
		}
	}
	if filepath.Dir(in) != filepath.Dir(root) {
		t.Fatal("use sibling directories")
	}
	check(filepath.WalkDir(in, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			t.Fatal("unexpected input type")
		}
		return nil
	}))
	check(os.Mkdir(root, 0700))
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "TMPDIR", "PATH"} {
		t.Setenv(k, root)
	}
	for _, agent := range []string{"codex", "hermes", "claude", "opencode"} {
		key := strings.ToUpper(agent) + "_HOME"
		if agent == "claude" {
			key = "CLAUDE_CONFIG_DIR"
		}
		if agent == "opencode" {
			key = "OPENCODE_DATA_DIR"
		}
		t.Setenv(key, filepath.Join(in, agent))
	}
	save := func(name string, x any) {
		b, e := json.Marshal(x)
		check(e)
		check(os.WriteFile(filepath.Join(root, name), b, 0600))
	}
	start, e := time.Parse(time.RFC3339Nano, os.Getenv("FROZEN_FROM"))
	check(e)
	end, e := time.Parse(time.RFC3339Nano, os.Getenv("FROZEN_TO"))
	check(e)
	bridge := filepath.Join(in, "bridge")
	seals, e := filepath.Glob(filepath.Join(bridge, "*.complete.json"))
	check(e)
	if len(seals) != 1 {
		t.Fatal("one sealed catalog required")
	}
	tr, e := clockolitime.LoadTransport(bridge, strings.TrimSuffix(filepath.Base(seals[0]), ".complete.json"))
	check(e)
	c, e := automaticSyncScopeForWindow(tr, activityWindow{Start: start, End: end})
	check(e)
	db := filepath.Join(root, "activity.sqlite")
	var report collectionReport
	for pass := 0; pass < 128; pass++ {
		var out, diag bytes.Buffer
		code := runPersistentCollect([]string{"collect", "--db", db, "--activity-start-utc", c.prepare.CohortStartUTC, "--activity-end-utc", c.prepare.CutoffUTC}, &out, &diag)
		report = collectionReport{}
		if code != 0 && out.Len() == 0 {
			t.Fatal(diag.String())
		}
		check(json.Unmarshal(out.Bytes(), &report))
		save(fmt.Sprintf("%03d", pass)+"-collection.json", report)
		t.Log(pass, report.Harnesses)
		if report.State != "partial" {
			break
		}
	}

	ctx := context.Background()
	selected := map[string]bool{"codex": true, "hermes": true, "opencode": true, "claude": true}
	allowed, deferred, e := automaticSelectedCursors(ctx, root, report, selected)
	check(e)
	save("inventory.json", allowed)
	t.Log("cursors", len(allowed), "deferred", deferred)
	c.automatic = true
	c.codexModel = os.Getenv("FROZEN_MODEL")
	if c.codexModel == "" {
		t.Fatal("model required")
	}
	c.cacheRoot = filepath.Join(root, "cache")
	check(os.Mkdir(c.cacheRoot, 0700))
	c.prepare.segmentMode = os.Getenv("FROZEN_CONTEXT")
	c.prepare.MatchingPolicy = attributionparity.GeneralLexicalPolicy
	c.prepare.sealed = &tr.Snapshot
	c.prepare.DB = db
	c.prepare.IdentityKey = filepath.Join(root, "identity.key")
	c.prepare.AliasKey = filepath.Join(root, "alias.key")
	check(attributionPrivateKey(c.prepare.AliasKey))
	graph, e := clockolitime.VerifiedRelationshipGraph(tr)
	check(e)
	c.prepare.Graph, e = automaticPrivateInput(root, "graph.json", graph)
	check(e)
	type entries = map[string]attributionsource.Entry
	ordinal := 0
	replay := func(inv entries) error {
		ordinal++
		tag := fmt.Sprintf("run%04d", ordinal)
		save(tag+".json", inv)
		f := c
		for _, v := range inv {
			if v.Agent == "hermes" {
				f.prepare.HermesState = v.SourcePath
				f.prepare.HermesLive = true
			}
		}
		f.prepare.SourceMap = filepath.Join(root, tag+".json")
		f.prepare.Output = filepath.Join(root, tag)
		inkey, err := runPreparationInputs(tr.Snapshot, f.prepare, inv)
		if err != nil {
			return err
		}
		prepared, err := PrepareAttributionRun(ctx, f.prepare)
		if err != nil {
			return err
		}
		wire, err := os.ReadFile(prepared.Wire)
		if err != nil {
			return err
		}
		var cases []attributionprovider.BatchCase
		if prepared.ProviderCases > 0 {
			cases, err = attributionprovider.ValidateBatchWire(wire)
			if err != nil {
				return err
			}
		}
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(inkey+"\x00"+f.provider+"\x00"+f.codexModel+"\x00")))
		pub, err := prepareAttributionRunPublication(ctx, f, prepared, tr.Snapshot, inv, key, fmt.Sprintf("%x", sha256.Sum256(wire)), cases)
		if err != nil {
			return err
		}
		defer pub.store.Close()
		save(tag+"-evidence.json", pub.input.Evidence)
		if len(cases) > 128 {
			return fmt.Errorf("durable capacity exceeded")
		}
		// Mirror the production preview. Never write semantic placeholders,
		// invocation records, or invented token counts to the isolated store.
		preview := pub.input
		for _, item := range cases {
			preview.Results = append(preview.Results, attributionprovider.BatchDecision{ID: item.ID, SelectedTaskIDs: []string{}, Confidence: "abstain", ReasonCode: "insufficient"})
		}
		rows, err := TranslatePortDecisions(pub.store, preview)
		if err != nil {
			return err
		}
		explicit := map[string]activitystore.ReconciliationCandidateSet{}
		for _, row := range rows {
			if row.Category != "explicit" {
				continue
			}
			set, ok := explicit[row.EvidenceID]
			if !ok {
				set = pub.publications[row.EvidenceID]
			}
			set.Decisions = append(set.Decisions, row)
			explicit[row.EvidenceID] = set
		}
		save(tag+"-explicit.json", explicit)
		if len(explicit) == 0 {
			return nil
		}
		var sets []activitystore.ReconciliationCandidateSet
		for _, v := range explicit {
			sets = append(sets, v)
		}
		if gate := attributionRunSourceGate(ctx, pub, inv, true, nil); gate != nil {
			if err = gate(); err != nil {
				return err
			}
		}
		if err = pub.store.PublishReconciliationCandidateSets(ctx, sets); err != nil {
			return err
		}
		for _, v := range inv {
			if v.Agent == "codex" {
				if err = activitycollect.CollectLinkedCodex(ctx, pub.store, v.SourcePath); err != nil {
					return err
				}
			}
		}
		if pub.live != nil {
			return activitycollect.CollectLinkedHermes(ctx, pub.store, f.prepare.HermesState, start, end)
		}
		return nil
	}
	run := func(inv entries) {
		e := replay(inv)
		if e != nil {
			t.Log("run", ordinal, e)
			save(fmt.Sprintf("run%04d-error.json", ordinal), e.Error())
		} else {
			t.Log("prepared", ordinal)
		}
	}
	hermes, e := ai.LocalHermesSQLiteSources(ctx)
	check(e)
	for _, src := range hermes {
		if !allowed["hermes\x00"+src.Path] {
			continue
		}
		groups, _, err := automaticHermesEntries(ctx, src.Path, c.prepare, nil)
		check(err)
		for _, inv := range groups {
			run(inv)
		}
	}
	for _, agent := range []string{"claude", "opencode", "codex"} {
		keys := []string{}
		for k, ok := range allowed {
			if ok && strings.HasPrefix(k, agent+"\x00") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			// Use one mapping page per call. Stop on a metadata-only EOF rather
			// than draining the single-file byte budget one EOF probe at a time.
			bounds := []string{c.prepare.CohortStartUTC, c.prepare.CutoffUTC}
			if agent == "codex" {
				bounds = nil
			}
			var inv entries
			var err error
			var offset int64
			for {
				page, cancel := context.WithTimeout(ctx, automaticSourceMapDeadline)
				inv, _, err = automaticSelectedSourceMapCursorProgress(page, "", automaticSourceMapWorkLimit, map[string]bool{agent: true}, 1, map[string]bool{k: true}, 0, nil, root, bounds...)
				cancel()
				if err != nil || len(inv) != 0 || agent != "codex" {
					break
				}
				var cp automaticMapCheckpoint
				err = automaticMapLoad(automaticMapStatePath(root, k), &cp)
				if err != nil || cp.Cursor.Offset <= offset || cp.Cursor.Offset == cp.Cursor.SourceSize {
					break
				}
				offset = cp.Cursor.Offset
			}
			if err != nil || len(inv) == 0 {
				t.Log("map deferred", agent, err)
				continue
			}
			run(inv)
		}
	}
	s, e := activitystore.OpenExisting(ctx, attributionOptions(db))
	check(e)
	defer s.Close()
	a := c.prepare
	scope := s.ScopedID("clockoli-time-scope", a.Destination, a.StorageLogin, a.ActorKind, a.ActorID)
	samples, e := s.WorkSamples(ctx, scope, start.UnixMilli(), end.UnixMilli())
	check(e)
	save("samples.json", samples)
	for point := end; point.After(start); point = point.AddDate(0, 0, -6) {
		cal, err := calendarProjection(s, tr, point)
		check(err)
		save("projection-"+point.Format("20060102")+".json", cal)
	}
	tasks := map[string][]string{}
	for _, r := range tr.Snapshot.CatalogRecords() {
		tasks[runPreparationTaskAlias(r.URL)] = []string{r.URL, s.ScopedID("clockoli-time-task", scope, r.TaskKind, r.TaskID)}
	}
	save("catalog.json", tasks)
}
