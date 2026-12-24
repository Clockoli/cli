package attributionprovider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func syntheticRequest() Request {
	return Request{Consent: true, EvidenceID: "ev-1", Activity: "Investigate cache eviction and refresh the synthetic index", Candidates: []Candidate{
		{ID: "task-cache", Label: "Cache eviction", Description: "Repair cache eviction during refresh"},
		{ID: "task-index", Label: "Index refresh", Description: "Update synthetic index after refresh"},
	}, Timeout: time.Second}
}

func TestEncodedRequestCarriesSemanticFields(t *testing.T) {
	r := syntheticRequest()
	encoded, err := encodeRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		EvidenceID string      `json:"evidence_id"`
		Activity   string      `json:"activity"`
		Candidates []Candidate `json:"candidates"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.EvidenceID != r.EvidenceID || decoded.Activity != r.Activity || len(decoded.Candidates) != 2 || decoded.Candidates[0].Label != r.Candidates[0].Label || decoded.Candidates[0].Description != r.Candidates[0].Description {
		t.Fatal("semantic context absent from encoded request")
	}
	if strings.Contains(string(encoded), "consent") || strings.Contains(string(encoded), "timeout") {
		t.Fatal("invocation controls leaked into encoded request")
	}
}

func TestSharedRequestValidationAndPrivacy(t *testing.T) {
	base := syntheticRequest()
	for _, tc := range []struct {
		name string
		edit func(*Request)
	}{
		{"missing activity", func(r *Request) { r.Activity = "" }},
		{"oversized activity", func(r *Request) { r.Activity = strings.Repeat("a", 2049) }},
		{"oversized description", func(r *Request) { r.Candidates[0].Description = strings.Repeat("a", 401) }},
		{"duplicate task", func(r *Request) { r.Candidates[1].ID = r.Candidates[0].ID }},
		{"unsafe evidence ID", func(r *Request) { r.EvidenceID = "../ev" }},
		{"unsafe task ID", func(r *Request) { r.Candidates[0].ID = "task/secret" }},
		{"credential task ID", func(r *Request) { r.Candidates[0].ID = "github_pat_abcdef" }},
		{"absolute path in activity", func(r *Request) { r.Activity = "Inspect /Users/example/private fixture" }},
		{"unicode adjoining path", func(r *Request) { r.Activity = "Проверь/Users/example/private" }},
		{"relative path", func(r *Request) { r.Activity = "Inspect ../private fixture" }},
		{"path in label", func(r *Request) { r.Candidates[0].Label = "Investigate /home/example/private" }},
		{"path in description", func(r *Request) { r.Candidates[0].Description = "See C:\\Users\\example" }},
		{"credential in activity", func(r *Request) { r.Activity = "Authorization: Bearer abc123" }},
		{"credential in label", func(r *Request) { r.Candidates[0].Label = "github_pat_abcdef" }},
		{"credential in description", func(r *Request) { r.Candidates[0].Description = "password=abc" }},
		{"email in label", func(r *Request) { r.Candidates[0].Label = "demo@example.test" }},
		{"control in description", func(r *Request) { r.Candidates[0].Description = "one\nsecret" }},
		{"url in activity", func(r *Request) { r.Activity = "https://example.test/private" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			r.Candidates = append([]Candidate(nil), base.Candidates...)
			tc.edit(&r)
			p := &TestProvider{}
			if _, err := p.Run(context.Background(), r); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("test provider: %v", err)
			}
			if p.Invocations() != 0 {
				t.Fatal("unsafe input invoked provider")
			}
			if _, err := (Provider{}).Run(context.Background(), r); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("real provider validation: %v", err)
			}
		})
	}
}

func TestTestProviderDecisionsAndCounts(t *testing.T) {
	var runner Runner = &TestProvider{Rules: []TestRule{
		{Contains: "cache eviction", Decision: DecisionMatched, Selections: []string{"task-cache", "task-index"}},
		{Contains: "ambiguous", Decision: DecisionAbstain},
	}}
	p := runner.(*TestProvider)
	r := syntheticRequest()
	got, err := runner.Run(context.Background(), r)
	if err != nil || got.Decision != DecisionMatched || got.Abstained || len(got.Selections) != 2 || got.Selections[0] != "task-cache" || got.Selections[1] != "task-index" {
		t.Fatalf("multi-task: %+v, %v", got, err)
	}
	r.Activity = "Investigate ambiguous synthetic behavior"
	got, err = runner.Run(context.Background(), r)
	if err != nil || got.Decision != DecisionAbstain || !got.Abstained || len(got.Selections) != 0 {
		t.Fatalf("abstain: %+v, %v", got, err)
	}
	r.Activity = "Inspect unrelated synthetic behavior"
	got, err = runner.Run(context.Background(), r)
	if err != nil || got.Decision != DecisionNoTask || got.Abstained || len(got.Selections) != 0 {
		t.Fatalf("no task: %+v, %v", got, err)
	}
	if p.Invocations() != 3 {
		t.Fatalf("invocations: %d", p.Invocations())
	}
}

func TestTestProviderFailClosedAndCancellation(t *testing.T) {
	r := syntheticRequest()
	cases := []struct {
		name        string
		p           *TestProvider
		request     Request
		ctx         context.Context
		want        error
		invocations int
	}{
		{"consent", &TestProvider{}, func() Request { v := r; v.Consent = false; return v }(), context.Background(), ErrConsentRequired, 0},
		{"nil context", &TestProvider{}, r, nil, ErrInvalidRequest, 0},
		{"unknown ID", &TestProvider{Rules: []TestRule{{Contains: "cache", Decision: DecisionMatched, Selections: []string{"unknown"}}}}, r, context.Background(), ErrInvalidOutput, 1},
		{"mismatched decision", &TestProvider{Rules: []TestRule{{Contains: "cache", Decision: DecisionNoTask, Selections: []string{"task-cache"}}}}, r, context.Background(), ErrInvalidOutput, 1},
		{"failed", &TestProvider{Failure: ErrFailed}, r, context.Background(), ErrFailed, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.p.Run(tc.ctx, tc.request)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error: %v", err)
			}
			if tc.p.Invocations() != tc.invocations {
				t.Fatalf("count: %d", tc.p.Invocations())
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &TestProvider{}
	if _, err := p.Run(ctx, r); !errors.Is(err, context.Canceled) || p.Invocations() != 0 {
		t.Fatalf("pre-cancel: %v, %d", err, p.Invocations())
	}
	p.Delay = time.Second
	ctx, cancel = context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := p.Run(ctx, r); !errors.Is(err, context.DeadlineExceeded) || p.Invocations() != 1 {
		t.Fatalf("in-flight cancel: %v, %d", err, p.Invocations())
	}
}
