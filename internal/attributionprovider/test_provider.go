package attributionprovider

import (
	"context"
	"strings"
	"sync"
	"time"
)

// TestRule matches a sanitized activity excerpt; first matching rule wins.
// Rules must be synthetic and must not contain reference or Gold labels.
type TestRule struct {
	Contains   string
	Decision   Decision
	Selections []string
}

// TestProvider is an in-memory deterministic Runner for synthetic orchestration.
// It never reads history, executes a model, or persists requests. Configure it
// before concurrent use; Invocations is safe to read concurrently.
type TestProvider struct {
	Rules   []TestRule
	Delay   time.Duration
	Failure error
	mu      sync.Mutex
	calls   int
}

func (p *TestProvider) Invocations() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *TestProvider) Run(ctx context.Context, r Request) (Result, error) {
	if !r.Consent {
		return Result{}, ErrConsentRequired
	}
	if !valid(r) || ctx == nil || p == nil || p.Delay < 0 {
		return Result{}, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	if p.Delay > 0 {
		timer := time.NewTimer(p.Delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-timer.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if p.Failure != nil {
		return Result{}, ErrFailed // never leak caller-provided errors or private content
	}
	for _, rule := range p.Rules {
		if !safeText(rule.Contains, 120, true) || !validDecision(rule.Decision, rule.Selections) {
			return Result{}, ErrInvalidOutput
		}
		seen := make(map[string]bool, len(rule.Selections))
		for _, id := range rule.Selections {
			found := false
			for _, c := range r.Candidates {
				if c.ID == id {
					found = true
					break
				}
			}
			if !found || seen[id] {
				return Result{}, ErrInvalidOutput
			}
			seen[id] = true
		}
		if strings.Contains(strings.ToLower(r.Activity), strings.ToLower(rule.Contains)) {
			return Result{Selections: append([]string{}, rule.Selections...), Decision: rule.Decision, Abstained: rule.Decision == DecisionAbstain}, nil
		}
	}
	return Result{Selections: []string{}, Decision: DecisionNoTask}, nil
}

var _ Runner = Provider{}
var _ Runner = (*TestProvider)(nil)
