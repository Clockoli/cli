package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type semanticReceipt struct {
	Status    string            `json:"status"`
	Model     string            `json:"model"`
	Checksums map[string]string `json:"checksums"`
	Usage     struct {
		Input  int64  `json:"input_tokens"`
		Cached *int64 `json:"cached_input_tokens"`
		Output int64  `json:"output_tokens"`
	} `json:"usage"`
}

func sumD(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

var badReceipt = errors.New("unverified semantic receipt")

type packetAttempt struct {
	Status     string `json:"status"`
	RequestSHA string `json:"request_sha256"`
}

func failedPacketStatus(err error) string {
	switch {
	case errors.Is(err, ap.ErrUnavailable), errors.Is(err, ap.ErrInvalidRequest), errors.Is(err, ap.ErrConsentRequired):
		return "preflight_failed"
	case errors.Is(err, ap.ErrInvalidOutput):
		return "response_invalid"
	default:
		// A timeout, interruption, or process failure may have consumed tokens.
		return "execution_uncertain"
	}
}

func replayD(dir string, p d.Packet, downstream bool) (semanticReceipt, []byte, map[string][]byte, error) {
	return readSemanticReceipt(dir, d.Schema, func(request []byte) bool {
		return bytes.Equal(request, p.Request()) || downstream && p.SameLayout(request)
	})
}

func readSemanticReceipt(dir, schema string, requestMatches func([]byte) bool) (semanticReceipt, []byte, map[string][]byte, error) {
	var rc semanticReceipt
	if !privateDirectory(dir) {
		return rc, nil, nil, badReceipt
	}
	files := map[string][]byte{}
	for _, name := range []string{"receipt.json", "request", "response", "events.jsonl", "schema.json"} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 {
			return rc, nil, nil, badReceipt
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return rc, nil, nil, badReceipt
		}
		if name == "receipt.json" {
			if !ap.UniqueJSON(b) || json.Unmarshal(b, &rc) != nil || rc.Status != "validated" || rc.Model == "" {
				return rc, nil, nil, badReceipt
			}
		} else if sumD(b) != rc.Checksums[name] {
			return rc, nil, nil, badReceipt
		}
		files[name] = b
	}
	if string(files["schema.json"]) != schema || !requestMatches(files["request"]) {
		return rc, nil, nil, badReceipt
	}
	actual, err := ap.StructuredEvents(files["events.jsonl"])
	if err != nil || !bytes.Equal(actual.Response, files["response"]) || rc.Usage.Input != actual.Usage.InputTokens || rc.Usage.Output != actual.Usage.OutputTokens || !equalCached(rc.Usage.Cached, actual.Usage.CachedInputTokens) {
		return rc, nil, nil, badReceipt
	}
	return rc, actual.Response, files, nil
}

func equalCached(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func liveD(ctx context.Context, runner ap.StructuredRunner, p d.Packet, model string) (semanticReceipt, []byte, map[string][]byte, error) {
	return callSemanticPacket(ctx, runner, p.Request(), d.Schema, model)
}

func callSemanticPacket(ctx context.Context, runner ap.StructuredRunner, req []byte, schema, model string) (semanticReceipt, []byte, map[string][]byte, error) {
	var rc semanticReceipt
	result, err := runner.RunStructured(ctx, ap.BatchRequest{Prompt: req, Consent: true, Timeout: 2 * time.Minute}, []byte(schema))
	if err != nil {
		if len(result.Events) != 0 {
			files := map[string][]byte{"failed-events.jsonl": result.Events}
			if len(result.Response) != 0 {
				usage, _ := json.Marshal(map[string]any{"input_tokens": result.Usage.InputTokens, "cached_input_tokens": result.Usage.CachedInputTokens, "output_tokens": result.Usage.OutputTokens})
				files["failed-usage.json"] = usage
			}
			return rc, nil, files, err
		}
		return rc, nil, nil, err
	}
	rc, files, err := makeSemanticReceipt(req, schema, model, result)
	return rc, result.Response, files, err
}

func makeSemanticReceipt(req []byte, schema, model string, result ap.StructuredResult) (semanticReceipt, map[string][]byte, error) {
	var rc semanticReceipt
	files := map[string][]byte{"request": req, "schema.json": []byte(schema), "response": result.Response, "events.jsonl": result.Events}
	rc.Status = "validated"
	rc.Model = model
	rc.Checksums = map[string]string{}
	for name, b := range files {
		rc.Checksums[name] = sumD(b)
	}
	rc.Usage.Input = result.Usage.InputTokens
	rc.Usage.Output = result.Usage.OutputTokens
	rc.Usage.Cached = result.Usage.CachedInputTokens
	receipt, err := json.Marshal(rc)
	files["receipt.json"] = receipt
	return rc, files, err
}

func (r *retrospective) publish(ctx context.Context, c strategyFlags, tr clockolitime.TransportSnapshot, plan d.Plan, seal string, from, end time.Time) error {
	live := c.approve != "" || c.exe != "" || c.model != "" || c.ack
	mode := "replay"
	if c.downstream {
		mode = "downstream-only"
		if c.replay == "" {
			return badReceipt
		}
	}
	if live && len(plan.Packets) > 0 {
		mode = "live"
		approved := strings.Split(c.approve, ",")
		if c.replay != "" || !c.ack || c.model == "" || !filepath.IsAbs(c.exe) || len(approved) != len(plan.Packets) {
			return ap.ErrConsentRequired
		}
		for i, p := range plan.Packets {
			if !p.SafeForTransmission() {
				return ap.ErrConsentRequired
			}
			if approved[i] != sumD(p.Request()) {
				return ap.ErrConsentRequired
			}
		}
	} else if c.replay == "" && len(plan.Packets) > 0 {
		return nil
	}
	algorithm := "strategy-d"
	if c.downstream {
		algorithm = "strategy-d-downstream"
	}
	var sets []activitystore.ReconciliationCandidateSet
	ownership := map[string]string{}
	for _, q := range plan.Withheld {
		ownership[q] = "technical_failure"
	}
	rev, ok, err := r.store.TimeScopeRevision(ctx, r.scope)
	if err != nil || !ok {
		return fmt.Errorf("semantic time scope: %w", activitystore.ErrConflict)
	}
	versions := map[string]int64{}
	for _, k := range plan.Keys {
		task := r.tasks[k]
		v, found, e := r.store.AttributionTaskRevision(ctx, task)
		if e != nil || !found {
			return fmt.Errorf("semantic task revision: %w", activitystore.ErrConflict)
		}
		versions[task] = v
	}
	for _, q := range plan.Withheld {
		ev := plan.Events[q].Evidence
		ob, found, e := r.store.ReconciliationObservationByID(ctx, ev)
		if e != nil || !found {
			return fmt.Errorf("withheld semantic observation: %w", activitystore.ErrConflict)
		}
		sets = append(sets, activitystore.ReconciliationCandidateSet{
			ScopeID: r.scope, EvidenceID: ev, AlgorithmVersion: algorithm,
			ModelID: "local", PromptVersion: "session-d", SemanticState: "technical_failure",
			CandidateSetID: r.store.ScopedID("session-d-withheld-set", r.scope, ev),
			ContextID:      r.store.ScopedID("session-d-withheld-context", r.scope, ev),
			SourceID:       ob.SourceID, SourceCursor: ob.SourceCursor, ScopeRevision: rev,
		})
	}
	if len(plan.Keys) == 0 {
		for i := 1; i <= len(plan.Events); i++ {
			q := fmt.Sprint("Q", i)
			if ownership[q] != "" {
				continue
			}
			ownership[q] = "awaiting_task"
			ev := plan.Events[q].Evidence
			ob, found, e := r.store.ReconciliationObservationByID(ctx, ev)
			if e != nil || !found {
				return fmt.Errorf("pending semantic observation: %w", activitystore.ErrConflict)
			}
			sets = append(sets, activitystore.ReconciliationCandidateSet{
				ScopeID: r.scope, EvidenceID: ev, AlgorithmVersion: algorithm,
				ModelID: "local", PromptVersion: "session-d", SemanticState: "awaiting_task",
				CandidateSetID: r.store.ScopedID("session-d-awaiting-set", r.scope, ev),
				ContextID:      r.store.ScopedID("session-d-awaiting-context", r.scope, ev),
				SourceID:       ob.SourceID, SourceCursor: ob.SourceCursor, ScopeRevision: rev,
			})
		}
	}
	for i, p := range plan.Packets {
		dir := filepath.Join(c.out, fmt.Sprint(i))
		var rc semanticReceipt
		var raw []byte
		var files map[string][]byte
		if live {
			if err = r.verify(ctx, seal); err != nil {
				return err
			}
			// Written before transmission. An interrupted process leaves an
			// explicit uncertain attempt rather than a reusable empty packet.
			if err = saveD(dir, "attempt.json", packetAttempt{"execution_uncertain", sumD(p.Request())}); err != nil {
				return err
			}
			rc, raw, files, err = liveD(ctx, ap.Provider{Executable: c.exe, Model: c.model}, p, c.model)
		} else {
			dir := c.replay
			if len(plan.Packets) > 1 {
				dir = filepath.Join(dir, fmt.Sprint(i))
			}
			rc, raw, files, err = replayD(dir, p, c.downstream)
		}
		if err != nil {
			if live {
				for name, b := range files {
					if saveErr := saveD(dir, name, b); saveErr != nil {
						return saveErr
					}
				}
				_ = saveD(dir, "attempt.json", packetAttempt{failedPacketStatus(err), sumD(p.Request())})
			}
			return fmt.Errorf("packet %d: %w", i, err)
		}
		for name, b := range files {
			if name == "request" {
				if !c.downstream {
					continue
				}
				name = "original-request"
			}
			if name == "schema.json" {
				continue
			}
			if c.downstream && name == "receipt.json" {
				name = "original-receipt.json"
			}
			if err = saveD(dir, name, b); err != nil {
				return err
			}
		}
		call := activitystore.AttributionInvocation{
			ID:            rc.Checksums["events.jsonl"],
			ContextID:     rc.Checksums["request"],
			ModelID:       rc.Model,
			PromptVersion: "session-d",
			InputTokens:   rc.Usage.Input,
			OutputTokens:  rc.Usage.Output,
		}
		if err = r.store.SaveAttributionInvocation(ctx, call); err != nil {
			return fmt.Errorf("save semantic invocation: %w", err)
		}
		owners, err := p.Validate(raw)
		if err != nil {
			if live {
				_ = saveD(dir, "attempt.json", packetAttempt{"response_invalid", sumD(p.Request())})
			}
			return fmt.Errorf("packet %d: %w", i, err)
		}
		if live {
			if err = saveD(dir, "attempt.json", packetAttempt{"validated", sumD(p.Request())}); err != nil {
				return err
			}
		}
		for _, session := range p.Sessions {
			for _, turn := range session.Evaluate {
				q := turn.ID
				owner := owners[q]
				if ownership[q] != "" || owner == "" {
					return badReceipt
				}
				ownership[q] = owner
				ev := plan.Events[q].Evidence
				ob, found, e := r.store.ReconciliationObservationByID(ctx, ev)
				if e != nil || !found {
					return fmt.Errorf("semantic observation: %w", activitystore.ErrConflict)
				}
				selected := strings.Split(owner, "+")
				semanticState := "assigned"
				if owner == "unrelated" || owner == "unresolved" {
					semanticState = owner
				}
				key := r.store.ScopedID("session-d-set", r.scope, call.ContextID, ev)
				set := activitystore.ReconciliationCandidateSet{
					ScopeID:          r.scope,
					EvidenceID:       ev,
					AlgorithmVersion: algorithm,
					ModelID:          call.ModelID,
					PromptVersion:    call.PromptVersion,
					CandidateSetID:   key,
					ContextID:        call.ContextID,
					SourceID:         ob.SourceID,
					SourceCursor:     ob.SourceCursor,
					ScopeRevision:    rev,
					SemanticState:    semanticState,
				}
				for j, k := range plan.Keys {
					task := r.tasks[k]
					decision := activitystore.ReconciliationDecision{
						ID:               r.store.ScopedID("session-d-decision", key, task),
						EvidenceID:       ev,
						ContextID:        call.ContextID,
						TaskID:           task,
						CandidateID:      r.store.ScopedID("session-d-choice", ev, task),
						CandidateSetID:   key,
						ModelID:          call.ModelID,
						PromptVersion:    call.PromptVersion,
						AlgorithmVersion: set.AlgorithmVersion,
						TaskRevision:     versions[task],
						ScopeID:          r.scope,
						ScopeRevision:    rev,
						SourceID:         ob.SourceID,
						SourceCursor:     ob.SourceCursor,
						Category:         "semantic",
						Outcome:          "abstained",
						SemanticState:    semanticState,
						InvocationID:     call.ID,
					}
					if slices.Contains(selected, fmt.Sprint("T", j+1)) {
						decision.Outcome = "linked"
						decision.Links = []string{task}
					}
					set.Decisions = append(set.Decisions, decision)
				}
				sets = append(sets, set)
			}
		}
	}
	if len(ownership) != len(plan.Events) {
		return badReceipt
	}
	if err = r.verify(ctx, seal); err != nil {
		return err
	}
	// No ownership is installed until every packet and source has passed validation.
	if err = r.store.PublishReconciliationCandidateSets(ctx, sets); err != nil {
		return fmt.Errorf("publish semantic decisions: %w", err)
	}
	for _, s := range r.sources {
		switch s.Harness {
		case "codex":
			err = activitycollect.CollectLinkedCodex(ctx, r.store, s.Path)
		case "hermes":
			h, closeHistory, e := historyFile(s.Path)
			if e != nil {
				return e
			}
			err = activitycollect.CollectLinkedHermesWithHistory(ctx, r.store, s.Path, r.contextStart(), r.end, h)
			closeHistory()
		}
		if err != nil {
			return fmt.Errorf("collect linked %s: %w", s.Harness, err)
		}
	}
	cal, err := projectScope(r.store, tr, r.scope, from, end.Add(-time.Millisecond))
	if err != nil {
		return fmt.Errorf("project semantic resources: %w", err)
	}
	if err = r.verify(ctx, seal); err != nil {
		return err
	}
	if err = saveD(r.out, "ownership.json", ownership); err != nil {
		return err
	}
	if err = saveD(r.out, "provenance.json", map[string]string{"mode": mode, "snapshot": seal}); err != nil {
		return err
	}
	if err = saveD(r.out, "calendar.tmp", cal); err != nil {
		return err
	}
	return os.Rename(filepath.Join(r.out, "calendar.tmp"), filepath.Join(r.out, "calendar.json"))
}
