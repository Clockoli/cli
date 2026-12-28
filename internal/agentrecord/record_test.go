package agentrecord

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestDailyRecordRoundTripSharedOverlapsAndMissingMetrics(t *testing.T) {
	at := time.Date(2026, 12, 22, 22, 59, 30, 123e6, time.UTC).UnixMilli()
	task := Task{"github_issue", "url:https://github.com/example/timer/issues/12", "https://github.com/example/timer/issues/12"}
	key := func(c string) string { return "ar1_" + strings.Repeat(c, 64) }
	makeRecord := func(c string) Record {
		uid, e := NewULID(at)
		if e != nil {
			t.Fatal(e)
		}
		date, e := CanonicalDate(at, "Europe/Podgorica")
		if e != nil {
			t.Fatal(e)
		}
		return Record{Version: 1, ID: uid, SourceKey: key(c), Agent: "hermes", Date: date, Timezone: "Europe/Podgorica", ObservedMS: at, Tasks: []Task{task}, CreatedMS: at, UpdatedMS: at}
	}
	first, second := makeRecord("a"), makeRecord("b")
	endDate, _ := CanonicalDate(at+60000, first.Timezone)
	if first.Date != "2026-12-22" || endDate != "2026-12-23" {
		t.Fatal(first.Date)
	}
	start2 := at + 30000
	first.Measurements = []Measurement{
		{Key: key("c"), Kind: "operation", AtMS: at + 60000, StartMS: &at, Requests: []string{first.SourceKey, second.SourceKey}, Tasks: []Task{task},
			Metrics: map[string]Metric{Execution: NewMetric(Execution, 60000)}},
		{Key: key("d"), Kind: "session_usage", Basis: "hermes-session", AtMS: at + 80000, Requests: []string{first.SourceKey, second.SourceKey}, Tasks: []Task{task},
			Metrics: map[string]Metric{Total: NewMetric(Total, 99), Reasoning: NewMetric(Reasoning, 11), Output: NewMetric(Output, 49), Cached: NewMetric(Cached, 50)}},
	}
	second.Measurements = []Measurement{{Key: key("e"), Kind: "operation", AtMS: at + 90000, StartMS: &start2, Requests: []string{second.SourceKey}, Tasks: []Task{task}, Metrics: map[string]Metric{Execution: NewMetric(Execution, 60000)}}}
	path := Path(first.Date)
	raw, e := Encode(path, []Record{second, first})
	if e != nil {
		t.Fatal(e)
	}
	rows, e := Decode(path, raw)
	if e != nil {
		t.Fatal(e)
	}
	twice, e := Encode(path, rows)
	if e != nil || !bytes.Equal(twice, raw) {
		t.Fatal("unstable JSONL")
	}
	report, e := Analyze(rows)
	if e != nil || report.Requests != 2 || report.ElapsedMS != 90000 || report.Metrics[Execution] != 120000 || report.Metrics[Total] != 99 || report.Metrics[Reasoning] != 11 || report.Incomplete != 2 {
		t.Fatalf("%+v %v", report, e)
	}
	if _, e = Decode(Path("2026-12-23"), raw); e == nil {
		t.Fatal("wrong partition accepted")
	}
	if _, e = Decode(path, bytes.Replace(raw, []byte(`"schema_version":1`), []byte(`"schema_version":2`), 1)); e == nil {
		t.Fatal("unknown record version accepted")
	}
	if _, e = Decode(path, bytes.Replace(raw, []byte(`"schema_version":1`), []byte(`"schema_version":1,"prompt":"private"`), 1)); e == nil {
		t.Fatal("unexpected field accepted")
	}
	if _, e = Decode(path, bytes.Replace(raw, []byte(`"schema_version":1`), []byte(`"schema_version":1,"schema_version":1`), 1)); e == nil {
		t.Fatal("ambiguous JSON accepted")
	}
	if _, e = Analyze([]Record{first, first}); e == nil {
		t.Fatal("duplicate identity accepted")
	}
}

func TestStableULIDAndTaskSafety(t *testing.T) {
	const at = 1780000000123
	key := "ar1_" + strings.Repeat("a", 64)
	id, e := StableULID(at, key)
	again, e2 := StableULID(at, key)
	other, e3 := StableULID(at, "ar1_"+strings.Repeat("b", 64))
	if e != nil || e2 != nil || e3 != nil || id != again || id == other || !ulidPattern.MatchString(id) {
		t.Fatal("ULID was not deterministic")
	}
	for _, p := range []string{"https://user:password@github.com/example/time/issues/12", "https://github.com/example/time/issues/12?private=1", "/Users/example/secrets", "../repo/12-task"} {
		if (Task{Kind: "url", ID: "url:" + p, URL: p}).Valid() {
			t.Fatalf("unsafe task reference accepted: %s", p)
		}
	}
}

func TestOptionalReasoningDoesNotInvalidateTheRecord(t *testing.T) {
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC).UnixMilli()
	key := "ar1_" + strings.Repeat("a", 64)
	id, err := StableULID(at, key)
	if err != nil {
		t.Fatal(err)
	}
	task := Task{"github_issue", "url:https://github.com/example/tool/issues/1", "https://github.com/example/tool/issues/1"}
	r := Record{Version: 1, ID: id, Agent: "codex", Date: "2026-12-15", Timezone: "UTC", SourceKey: key, ObservedMS: at,
		Tasks: []Task{task}, PrimaryModel: "model", PrimaryReasoning: &ReasoningConfig{Evidence: TurnContext, Effort: "xhigh"}, CreatedMS: at, UpdatedMS: at}
	path := Path(r.Date)
	encoded, err := Encode(path, []Record{r})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ replacement, want string }{
		{`"effort":"xhigh","future":"example"`, "xhigh"},
		{`"effort":{"unknown":"format"}`, ""},
		{`"effort":"provider-native"`, "provider-native"},
	} {
		raw := bytes.Replace(encoded, []byte(`"effort":"xhigh"`), []byte(tc.replacement), 1)
		decoded, err := Decode(path, raw)
		if err != nil {
			t.Fatal(err)
		}
		var effort string
		if decoded[0].PrimaryReasoning != nil {
			effort = decoded[0].PrimaryReasoning.Effort
		}
		if effort != tc.want {
			t.Fatalf("effort %q, want %q", effort, tc.want)
		}
	}
}
