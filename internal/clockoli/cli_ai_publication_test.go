package clockoli

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/internal/clockoligit"
)

func TestAIHistoricalUpsertPreservesMeasurementsAndRemovalRequiresEvidence(t *testing.T) {
	at := time.Date(2026, 8, 7, 7, 0, 0, 0, time.UTC)
	key := func(c string) string { return "ar1_" + strings.Repeat(c, 64) }
	task := agentrecord.Task{Kind: "github_issue", ID: "url:https://github.com/example/other/issues/7", URL: "https://github.com/example/other/issues/7"}
	q := agentrecord.Record{Version: 1, SourceKey: key("a"), Agent: "codex", Date: "2026-08-07", Timezone: "UTC", ObservedMS: at.UnixMilli(), Tasks: []agentrecord.Task{task}}
	measure := agentrecord.Measurement{Key: key("b"), Kind: "usage", AtMS: at.Add(time.Minute).UnixMilli(), Requests: []string{q.SourceKey}, Tasks: q.Tasks, Metrics: map[string]agentrecord.Metric{
		agentrecord.Total: agentrecord.NewMetric(agentrecord.Total, 111), agentrecord.Cached: agentrecord.NewMetric(agentrecord.Cached, 73)}}
	p := aiProjection{Records: map[string]agentrecord.Record{q.SourceKey: q}, Measurements: map[string]agentrecord.Measurement{measure.Key: measure}, ValidTasks: map[agentrecord.Task]bool{task: true}}
	var e error
	merge := func(tree clockoligit.AITree, p aiProjection, when time.Time) (clockoligit.AIChanges, clockoligit.AITree) {
		c, err := mergeAI(tree, p, when, nil)
		if err != nil {
			t.Fatal(err)
		}
		for path, blob := range c.Files {
			if tree.Files == nil {
				tree.Files = map[string][]byte{}
			}
			if len(blob) == 0 {
				delete(tree.Files, path)
			} else {
				tree.Files[path] = blob
			}
		}
		tree.Records = nil
		for path, blob := range tree.Files {
			var v []agentrecord.Record
			v, e = agentrecord.Decode(path, blob)
			if e != nil {
				t.Fatal(e)
			}
			tree.Records = append(tree.Records, v...)
		}
		return c, tree
	}
	created, tree := merge(clockoligit.AITree{}, p, at.Add(time.Hour))
	duplicate, _ := merge(clockoligit.AITree{}, p, at.Add(time.Hour))
	if created.Created != 1 || !reflect.DeepEqual(created.Files, duplicate.Files) {
		t.Fatal("nondeterministic daily serialization")
	}
	noOp, tree := merge(tree, p, at.Add(3*time.Hour))
	if len(noOp.Files) != 0 {
		t.Fatal("unchanged record staged")
	}
	first := tree.Records[0]
	// A downward correction replaces the verified total. Missing cached
	// counters from a later partial view must not erase the previous counter.
	measure.Metrics = map[string]agentrecord.Metric{agentrecord.Total: agentrecord.NewMetric(agentrecord.Total, 90)}
	p.Measurements[measure.Key] = measure
	changed, tree := merge(tree, p, at.Add(4*time.Hour))
	after := tree.Records[0]
	if changed.Updated != 1 || first.ID != after.ID || first.CreatedMS != after.CreatedMS || first.UpdatedMS >= after.UpdatedMS ||
		after.Measurements[0].Metrics[agentrecord.Total].Value != 90 || after.Measurements[0].Metrics[agentrecord.Cached].Value != 73 {
		t.Fatal("correction lost stable identity or verified metrics")
	}
	// A historical detached tool measurement must be retired even when
	// the source is unavailable on this pass. Keep the native usage.
	bg := agentrecord.Measurement{Key: key("c"), Kind: "operation", Basis: "background-tool",
		AtMS: at.Add(time.Hour).UnixMilli(), Requests: []string{q.SourceKey}, Tasks: q.Tasks,
		Metrics: map[string]agentrecord.Metric{agentrecord.Execution: agentrecord.NewMetric(agentrecord.Execution, 450)}}
	tree.Records[0].Measurements = append(tree.Records[0].Measurements, bg)
	path := agentrecord.Path(q.Date)
	tree.Files[path], e = agentrecord.Encode(path, tree.Records)
	if e != nil {
		t.Fatal(e)
	}
	q.PrimaryModel = "local/previously-unseen-model"
	p.Records[q.SourceKey] = q
	correctedLifecycle, tree := merge(tree, p, at.Add(5*time.Hour))
	after = tree.Records[0]
	if correctedLifecycle.Updated != 1 || after.PrimaryModel != q.PrimaryModel || len(after.Measurements) != 1 ||
		after.ID != first.ID || after.Measurements[0].Metrics[agentrecord.Total].Value != 90 {
		t.Fatal("retiring detached lifetime changed retained native work")
	}

	p.Records, p.Measurements = nil, nil
	empty, tree := merge(tree, p, at.Add(5*time.Hour))
	if len(empty.Files) != 0 || !reflect.DeepEqual(tree.Records[0], after) {
		t.Fatal("temporary omission destroyed history")
	}
	replacement := agentrecord.Task{Kind: "github_issue", ID: "url:https://github.com/example/other/issues/8", URL: "https://github.com/example/other/issues/8"}
	p.ValidTasks[replacement] = true
	p.Assigned = map[string][]agentrecord.Task{q.SourceKey: {replacement}}
	corrected, tree := merge(tree, p, at.Add(6*time.Hour))
	if corrected.Updated != 1 || tree.Records[0].ID != first.ID ||
		tree.Records[0].Measurements[0].Tasks[0] != replacement ||
		tree.Records[0].Measurements[0].Metrics[agentrecord.Total].Value != 90 {
		t.Fatal("explicit task correction did not preserve confirmed resources")
	}
	p.Unrelated = map[string]bool{q.SourceKey: true}
	removed, tree := merge(tree, p, at.Add(7*time.Hour))
	if removed.Removed != 1 || len(tree.Files) != 0 {
		t.Fatal("explicit invalidation was not applied")
	}
	p.Unrelated, p.Assigned = nil, nil
	p.Records = map[string]agentrecord.Record{q.SourceKey: q}
	restored, tree := merge(tree, p, at.Add(8*time.Hour))
	if restored.Created != 1 || tree.Records[0].ID != first.ID || tree.Records[0].CreatedMS != first.CreatedMS {
		t.Fatal("re-confirmation changed the original ULID or creation time")
	}
}

func TestHermesSessionModelPublicationReplacesCounterWithoutDuplication(t *testing.T) {
	at := time.Date(2026, 8, 7, 7, 0, 0, 0, time.UTC)
	key := func(c string) string { return "ar1_" + strings.Repeat(c, 64) }
	task := agentrecord.Task{Kind: "github_issue", ID: "url:https://github.com/example/tool/issues/1", URL: "https://github.com/example/tool/issues/1"}
	req := agentrecord.Record{Version: 1, SourceKey: key("a"), Agent: "hermes", Date: "2026-08-07", Timezone: "UTC", ObservedMS: at.UnixMilli(), Tasks: []agentrecord.Task{task}}
	usage := agentrecord.Measurement{Key: key("b"), Kind: "session_usage", Basis: "hermes-session-snapshot", AtMS: at.UnixMilli(), Requests: []string{req.SourceKey}, Tasks: req.Tasks}
	usage.Metrics = map[string]agentrecord.Metric{agentrecord.Total: agentrecord.NewMetric(agentrecord.Total, 28)}
	p := aiProjection{Records: map[string]agentrecord.Record{req.SourceKey: req}, ValidTasks: map[agentrecord.Task]bool{task: true}, Measurements: map[string]agentrecord.Measurement{usage.Key: usage}}
	apply := func(tree clockoligit.AITree, when time.Time) (clockoligit.AITree, bool) {
		t.Helper()
		change, err := mergeAI(tree, p, when, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(change.Files) == 0 {
			return tree, false
		}
		path := agentrecord.Path(req.Date)
		records, err := agentrecord.Decode(path, change.Files[path])
		if err != nil || len(records) != 1 {
			t.Fatalf("publication read-back: %v, %d records", err, len(records))
		}
		var total int64
		for _, m := range records[0].Measurements {
			total += m.Metrics[agentrecord.Total].Value
			if m.StartMS != nil || m.AtMS != usage.AtMS {
				t.Fatal("session model usage acquired new timestamps")
			}
		}
		if total != 28 {
			t.Fatalf("published %d tokens, want 28", total)
		}
		return clockoligit.AITree{Files: change.Files, Records: records}, true
	}
	before, _ := apply(clockoligit.AITree{}, at)
	first, second := usage, usage
	first.Model = "gpt-5"
	first.Metrics = map[string]agentrecord.Metric{agentrecord.Total: agentrecord.NewMetric(agentrecord.Total, 8)}
	second.Model = "gpt-5-mini"
	second.Key = sessionModelKey(usage.Key, second.Model)
	second.Metrics = map[string]agentrecord.Metric{agentrecord.Total: agentrecord.NewMetric(agentrecord.Total, 20)}
	p.Measurements[first.Key], p.Measurements[second.Key] = first, second
	p.SessionModelParts = map[string]string{second.Key: first.Key}
	broken := second
	broken.Tasks = nil
	p.Measurements[second.Key] = broken
	if _, changed := apply(before, at.Add(time.Hour)); changed {
		t.Fatal("published part of an invalid model breakdown")
	}
	p.Measurements[second.Key] = second
	after, changed := apply(before, at.Add(time.Hour))
	if !changed || after.Records[0].ID != before.Records[0].ID || len(after.Records[0].Measurements) != 2 {
		t.Fatal("model split changed request identity or omitted a model")
	}
	if _, changed := apply(after, at.Add(2*time.Hour)); changed {
		t.Fatal("unchanged split rewrote the historical file")
	}
	p.Measurements = map[string]agentrecord.Measurement{usage.Key: usage}
	p.SessionModelParts = nil
	restored, changed := apply(after, at.Add(3*time.Hour))
	if !changed || len(restored.Records[0].Measurements) != 1 {
		t.Fatal("old model part survived replacement of its counter")
	}
	whole := usage
	whole.Metrics = map[string]agentrecord.Metric{
		agentrecord.Input:  agentrecord.NewMetric(agentrecord.Input, 8),
		agentrecord.Cached: agentrecord.NewMetric(agentrecord.Cached, 9),
		agentrecord.Output: agentrecord.NewMetric(agentrecord.Output, 11),
		agentrecord.Total:  agentrecord.NewMetric(agentrecord.Total, 28),
	}
	p.Measurements[whole.Key] = whole
	wholeTree, changed := apply(restored, at.Add(4*time.Hour))
	if !changed {
		t.Fatal("verified categories were not written")
	}
	anchor := usage
	anchor.Metrics = map[string]agentrecord.Metric{
		agentrecord.Output: agentrecord.NewMetric(agentrecord.Output, 3),
		agentrecord.Total:  agentrecord.NewMetric(agentrecord.Total, 14),
	}
	p.Measurements[anchor.Key] = anchor
	if _, changed := apply(wholeTree, at.Add(5*time.Hour)); changed {
		t.Fatal("partial anchor must not downgrade the verified session total")
	}
}

func TestBackgroundAIPublicationGates(t *testing.T) {
	d := &dailyRun{}
	d.Started = 10
	d.InputSource = "bridge"
	d.Phase = "collected"
	if shouldPublishBackgroundAI(0, d) {
		t.Fatal("bridge attribution triggered Git output")
	}
	d.InputSource = "git"
	if !shouldPublishBackgroundAI(0, d) {
		t.Fatal("resource-only pass did not qualify")
	}
	d.Phase, d.Reason, d.Matching = "partial", "export_unavailable", 11
	if !shouldPublishBackgroundAI(1, d) {
		t.Fatal("optional calendar blocked persisted attribution")
	}
	d.Matching = 9
	if shouldPublishBackgroundAI(1, d) {
		t.Fatal("failed semantic pass triggered publication")
	}
	d.Phase, d.Reason, d.Collection = "partial", "semantic_pass_failed", 11
	if !shouldPublishBackgroundAI(1, d) {
		t.Fatal("recoverable semantic failure blocked already confirmed work")
	}
	d.Reason = "semantic_model_unavailable"
	if !shouldPublishBackgroundAI(1, d) {
		t.Fatal("unavailable provider blocked already confirmed work")
	}
	d.Phase, d.Reason = "waiting", "git_input_stale"
	if shouldPublishBackgroundAI(1, d) {
		t.Fatal("stale input triggered publication")
	}
}

func TestUnknownMeasurementReadbackRemainsUnchanged(t *testing.T) {
	at := time.Date(2026, 8, 7, 7, 0, 0, 0, time.UTC)
	key := func(c string) string { return "ar1_" + strings.Repeat(c, 64) }
	task := agentrecord.Task{Kind: "github_issue", ID: "url:https://github.com/example/tool/issues/1", URL: "https://github.com/example/tool/issues/1"}
	req := agentrecord.Record{Version: 1, SourceKey: key("a"), Agent: "codex", Date: "2026-08-07", Timezone: "UTC", ObservedMS: at.UnixMilli(), Tasks: []agentrecord.Task{task}}
	m := agentrecord.Measurement{Key: key("b"), Kind: "operation", AtMS: at.UnixMilli(), Requests: []string{req.SourceKey}, Tasks: req.Tasks, Metrics: map[string]agentrecord.Metric{}}
	p := aiProjection{Records: map[string]agentrecord.Record{req.SourceKey: req}, Measurements: map[string]agentrecord.Measurement{m.Key: m}, ValidTasks: map[agentrecord.Task]bool{task: true}}
	first, err := mergeAI(clockoligit.AITree{}, p, at, nil)
	if err != nil || first.Created != 1 {
		t.Fatalf("first record: %+v %v", first, err)
	}
	path := agentrecord.Path(req.Date)
	published, err := agentrecord.Decode(path, first.Files[path])
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := mergeAI(clockoligit.AITree{Files: first.Files, Records: published}, p, at.Add(time.Hour), nil)
	if err != nil || repeated.Updated != 0 || len(repeated.Files) > 0 {
		t.Fatalf("unknown measurement caused a timestamp-only update: %+v %v", repeated, err)
	}
}

func TestGitAIInvalidMeasurementDoesNotBlockIndependentRequests(t *testing.T) {
	at := time.Date(2026, 8, 7, 7, 0, 0, 0, time.UTC)
	key := func(c string) string { return "ar1_" + strings.Repeat(c, 64) }
	task := agentrecord.Task{Kind: "github_issue", ID: "url:https://github.com/example/other/issues/7", URL: "https://github.com/example/other/issues/7"}
	row := func(id, agent string) agentrecord.Record {
		return agentrecord.Record{Version: 1, SourceKey: id, Agent: agent, Date: "2026-08-07", Timezone: "UTC", ObservedMS: at.UnixMilli(), Tasks: []agentrecord.Task{task}}
	}
	q, other := row(key("a"), "codex"), row(key("b"), "claude")
	measure := func(id string, request agentrecord.Record, amount int64) agentrecord.Measurement {
		return agentrecord.Measurement{Key: id, Kind: "usage", AtMS: at.UnixMilli(),
			Requests: []string{request.SourceKey}, Tasks: request.Tasks,
			Metrics: map[string]agentrecord.Metric{agentrecord.Total: agentrecord.NewMetric(agentrecord.Total, amount)}}
	}
	bad, good := measure(key("c"), q, -1), measure(key("d"), other, 9)
	p := aiProjection{Records: map[string]agentrecord.Record{q.SourceKey: q, other.SourceKey: other},
		Measurements: map[string]agentrecord.Measurement{bad.Key: bad, good.Key: good}}
	plan, err := mergeAI(clockoligit.AITree{}, p, at.Add(time.Second), nil)
	if err != nil || plan.Created != 2 || plan.DeferredMeasurements != 1 {
		t.Fatalf("valid records blocked: %+v %v", plan, err)
	}
	report, err := aiReadBack(plan.Files)
	if err != nil || report.Analytics.Totals.Metrics[agentrecord.Total] != 9 {
		t.Fatalf("wrong measures: %+v %v", report.Analytics.Totals, err)
	}
}

func TestPrimaryModelFromMainResponsesRequiresOneConsistentOperation(t *testing.T) {
	const key = "request"
	start := int64(1000)
	operation := agentrecord.Measurement{Kind: "operation", Basis: "native-turn", StartMS: &start, AtMS: 2200, Requests: []string{key}}
	response := agentrecord.Measurement{Kind: "usage", Basis: "native-response", Model: "custom/Model-1", AtMS: 2200, Requests: []string{key}}
	tests := []struct {
		name   string
		modify func(*agentrecord.Record)
		want   string
	}{
		{"codex main response", func(*agentrecord.Record) {}, "custom/Model-1"},
		{"claude main response", func(r *agentrecord.Record) {
			r.Agent = "claude"
			r.Measurements[0].Basis = "event-turn"
			r.Measurements[1].Basis = "event-turn"
		}, "custom/Model-1"},
		{"fallback", func(r *agentrecord.Record) {
			second := response
			second.Model = "other"
			r.Measurements = append(r.Measurements, second)
		}, ""},
		{"delegated execution", func(r *agentrecord.Record) {
			second := operation
			second.Basis = "derived-worker"
			r.Measurements = append(r.Measurements, second)
		}, ""},
		{"without native boundaries", func(r *agentrecord.Record) { r.Measurements[0].StartMS = nil }, ""},
		{"outside the interval", func(r *agentrecord.Record) { r.Measurements[1].AtMS = 2400 }, ""},
		{"shared response", func(r *agentrecord.Record) { r.Measurements[1].Requests = []string{key, "other"} }, ""},
		{"fallback aggregate", func(r *agentrecord.Record) { r.Measurements[1].Basis = "native-counter" }, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := agentrecord.Record{SourceKey: key, Agent: "codex", Measurements: []agentrecord.Measurement{operation, response}}
			tc.modify(&r)
			if got := primaryModelFromMainResponses(r); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGitAIReasoningEnrichmentOnlyChangesOptionalMetadata(t *testing.T) {
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	key := func(c string) string { return "ar1_" + strings.Repeat(c, 64) }
	task := agentrecord.Task{Kind: "github_issue", ID: "url:https://github.com/example/tool/issues/1", URL: "https://github.com/example/tool/issues/1"}
	id, err := agentrecord.StableULID(at.UnixMilli(), key("a"))
	if err != nil {
		t.Fatal(err)
	}
	r := agentrecord.Record{Version: 1, ID: id, SourceKey: key("a"), Agent: "codex", Date: "2026-12-15", Timezone: "UTC",
		ObservedMS: at.UnixMilli(), CreatedMS: at.UnixMilli(), UpdatedMS: at.UnixMilli(), PrimaryModel: "model", Tasks: []agentrecord.Task{task}}
	r.Measurements = []agentrecord.Measurement{{Key: key("b"), Kind: "usage", AtMS: r.ObservedMS, Model: "model", Requests: []string{r.SourceKey}, Tasks: r.Tasks,
		Metrics: map[string]agentrecord.Metric{agentrecord.Total: agentrecord.NewMetric(agentrecord.Total, 7), agentrecord.Output: agentrecord.NewMetric(agentrecord.Output, 5)}}}
	file := agentrecord.Path(r.Date)
	b, err := agentrecord.Encode(file, []agentrecord.Record{r})
	if err != nil {
		t.Fatal(err)
	}
	existing := clockoligit.AITree{Files: map[string][]byte{file: b}, Records: []agentrecord.Record{r}}
	p := aiProjection{ValidTasks: map[agentrecord.Task]bool{task: true}, RetainedEffort: map[string]activitystore.NativeReasoning{
		key("a"): {Kind: "request", Model: "model", Config: agentrecord.ReasoningConfig{Evidence: "turn-context", Effort: "high"}},
		key("b"): {Kind: "usage", Model: "model", Config: agentrecord.ReasoningConfig{Evidence: "turn-context", Effort: "medium"}},
	}}
	update, err := mergeAI(existing, p, at.Add(time.Minute), nil)
	if err != nil || len(update.Files) != 1 {
		t.Fatalf("expected one update: %v", err)
	}
	after, err := agentrecord.Decode(file, update.Files[file])
	if err != nil {
		t.Fatal(err)
	}
	newRecord := after[0]
	if newRecord.PrimaryReasoning.Effort != "high" || newRecord.Measurements[0].Reasoning.Effort != "medium" {
		t.Fatal("wrong effort allocation")
	}
	next := clockoligit.AITree{Files: update.Files, Records: after}
	replay, err := mergeAI(next, p, at.Add(2*time.Minute), nil)
	if err != nil || len(replay.Files) != 0 {
		t.Fatalf("replay changed files: %v %v", len(replay.Files), err)
	}
	m := append([]agentrecord.Measurement(nil), newRecord.Measurements...)
	m[0].Reasoning = nil
	newRecord.Measurements = m
	newRecord.PrimaryReasoning = nil
	if !equalAI(r, newRecord) {
		t.Fatal("enrichment changed resource totals or identities")
	}
}
