//go:build clockoli_synthetic_eval

package clockoli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	provider "github.com/Clockoli/cli/internal/attributionprovider"
)

// Test binary only. No path or stdin for data, credentials or expected answers.
// A dry run and a local double never resolve or invoke an executable.
var (
	evalMode    = flag.String("evaluation", "dry", "dry, double or codex")
	evalModel   = flag.String("evaluation-model", "", "explicit provider model slug")
	evalExe     = flag.String("evaluation-executable", "", "absolute path to approved CLI")
	evalOpt     = flag.Bool("approve-synthetic-inference", false, "allow synthetic provider calls")
	evalPreview = flag.Bool("inspect-synthetic", false, "print only synthetic wires in dry mode")
	evalCalls   = flag.Int("evaluation-calls", 0, "request limit")
	evalBudget  = flag.Int64("evaluation-tokens", 0, "total planning budget, with measured stop between batches")
)

type syntheticDouble struct{}

func (syntheticDouble) RunBatch(_ context.Context, r provider.BatchRequest) (provider.BatchResult, error) {
	cases, e := provider.ValidateBatchWire(r.Prompt)
	if e != nil {
		return provider.BatchResult{}, e
	}
	out := provider.BatchResult{}
	for i, c := range cases {
		d := provider.BatchDecision{ID: c.ID, SelectedTaskIDs: []string{}, Confidence: "abstain", ReasonCode: "insufficient"}
		if i%2 == 0 {
			d.SelectedTaskIDs = []string{c.TaskOptions[0]}
			d.Confidence = "low"
			d.ReasonCode = "contextual_work"
		}
		out.Results = append(out.Results, d)
	}
	return out, nil
}

func TestSyntheticEvaluation(t *testing.T) {
	var runner provider.BatchRunner
	switch *evalMode {
	case "dry":
	case "double":
		runner = syntheticDouble{}
	case "codex":
		if !*evalOpt || *evalModel == "" || !filepath.IsAbs(*evalExe) || *evalPreview || os.Getenv("CLOCKOLI_FROZEN_REPLAY") != "" {
			t.Fatal("separate synthetic-only approval, executable and model required")
		}
		runner = provider.Provider{Executable: *evalExe, Model: *evalModel}
	default:
		t.Fatal("unsupported evaluation mode")
	}
	names := []string{"reference", "development", "holdout"}
	var sets []studyResult
	var plan, spent int64
	reserve := func(n int) int64 { return 14000 + int64((n+2)/3) + 4096 }
	for _, set := range names {
		s := runStudy(t, set)
		plan += reserve(len(s.wire))
		sets = append(sets, s)
		if *evalMode == "dry" && *evalPreview {
			fmt.Println(string(s.wire))
		}
	}
	t.Logf("mode=%s planned calls=%d planning tokens=%d", *evalMode, len(sets), plan)
	if runner == nil {
		return
	}
	if *evalCalls < len(sets) || *evalBudget < plan {
		t.Fatal("insufficient budget before first invocation")
	}
	for i, s := range sets {
		if spent+reserve(len(s.wire)) > *evalBudget {
			t.Fatal("budget stop")
		}
		cases, e := provider.ValidateBatchWire(s.wire)
		gcheck(t, e)
		start := time.Now()
		result, e := runner.RunBatch(t.Context(), provider.BatchRequest{Consent: *evalOpt, Prompt: s.wire, Timeout: 2 * time.Minute})
		gcheck(t, e)
		elapsed := time.Since(start)
		spent += result.InputTokens + result.OutputTokens
		b, e := json.Marshal(map[string]any{"results": result.Results})
		gcheck(t, e)
		answers, e := provider.DecodeBatchResponse(b, cases)
		gcheck(t, e)
		var tp, fp, abstain int
		for _, d := range answers {
			if len(d.SelectedTaskIDs) == 0 {
				abstain++
			}
			for _, task := range d.SelectedTaskIDs {
				if task == s.truth[d.ID] {
					tp++
				} else {
					fp++
				}
			}
		}
		var relevant int
		for _, c := range cases {
			if s.truth[c.ID] != "" {
				relevant++
			}
		}
		cached := "unknown"
		if result.CachedInputTokens != nil {
			cached = fmt.Sprint(*result.CachedInputTokens)
		}
		t.Logf("%s %s escalated=%d precision=%d/%d recall=%d/%d abstentions=%d elapsed=%s input=%d cached=%s output=%d cost=unavailable", *evalMode, names[i], len(cases), tp, tp+fp, tp, relevant, abstain, elapsed, result.InputTokens, cached, result.OutputTokens)
		if spent > *evalBudget {
			t.Fatal("measured usage exceeded planning budget")
		}
	}
}
