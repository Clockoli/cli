package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

type attributionRunFlags struct {
	generic                                                                     *genericMapping
	prepare                                                                     AttributionRunPreparation
	cacheRoot, provider, codexExecutable, codexModel, reviewedSHA, testResponse string
	automatic                                                                   bool
	complete, acknowledge                                                       bool
}

func parseAttributionRun(args []string) (attributionRunFlags, bool) {
	var c attributionRunFlags
	f := flag.NewFlagSet("attribution run", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&c.prepare.DB, "db", "", "existing private attribution store")
	f.StringVar(&c.prepare.Directory, "directory", "", "complete local time export")
	f.StringVar(&c.prepare.SourceMap, "source-map", "", "explicit authorized source inventory")
	f.StringVar(&c.prepare.IdentityKey, "identity-key", "", "source identity key")
	f.StringVar(&c.prepare.AliasKey, "alias-key", "", "activity alias key")
	f.StringVar(&c.prepare.HermesState, "hermes-state", "", "sealed native Hermes snapshot")
	f.StringVar(&c.prepare.Graph, "graph", "", "retrospective relationship graph")
	f.StringVar(&c.cacheRoot, "cache-root", "", "owner-private run cache root")
	f.StringVar(&c.prepare.StorageLogin, "storage-login", "", "validated time export login")
	f.StringVar(&c.prepare.Destination, "destination", "", "time repository scope")
	f.StringVar(&c.prepare.ActorKind, "actor-kind", "", "actor kind")
	f.StringVar(&c.prepare.ActorID, "actor-id", "", "actor identity")
	f.StringVar(&c.prepare.MatchingPolicy, "matching-policy", "", "optional automatic matching policy for a fixed-input replay")
	f.StringVar(&c.prepare.CohortStartUTC, "cohort-start-utc", "", "explicit cohort start")
	f.StringVar(&c.prepare.CutoffUTC, "cutoff-utc", "", "explicit exclusive UTC cutoff")
	f.StringVar(&c.provider, "provider", "codex", "codex or test")
	f.StringVar(&c.codexExecutable, "codex-executable", "", "authenticated Codex CLI")
	f.StringVar(&c.codexModel, "codex-model", "", "model name")
	f.StringVar(&c.reviewedSHA, "reviewed-sha256", "", "locally reviewed exact wire hash")
	f.StringVar(&c.testResponse, "test-response", "", "owner-private synthetic response fixture (test only)")
	f.BoolVar(&c.complete, "complete", false, "complete snapshot")
	f.BoolVar(&c.prepare.AttestUnfiltered, "attest-unfiltered", false, "unfiltered complete export")
	f.BoolVar(&c.acknowledge, "ack-codex-read-only-risk", false, "accept local Codex risk")
	if f.Parse(args) != nil || f.NArg() != 0 || (c.prepare.MatchingPolicy != "" && c.prepare.MatchingPolicy != attributionparity.GeneralLexicalPolicy) || !c.complete || !c.prepare.AttestUnfiltered {
		return c, false
	}
	for _, path := range []string{c.prepare.DB, c.prepare.Directory, c.prepare.SourceMap, c.prepare.IdentityKey, c.prepare.AliasKey, c.prepare.Graph, c.cacheRoot} {
		if !filepath.IsAbs(path) {
			return c, false
		}
	}
	if c.prepare.HermesState != "" && !filepath.IsAbs(c.prepare.HermesState) {
		return c, false
	}
	if c.prepare.StorageLogin == "" || !safeImportScopeValue(c.prepare.Destination, 2048) || !safeImportScopeValue(c.prepare.ActorKind, 96) || !safeImportScopeValue(c.prepare.ActorID, 256) || c.prepare.CohortStartUTC == "" || c.prepare.CutoffUTC == "" || c.provider != "codex" && c.provider != "test" {
		return c, false
	}
	if c.provider == "codex" && (!filepath.IsAbs(c.codexExecutable) || c.codexModel == "" || c.testResponse != "" || (c.reviewedSHA != "" && !c.acknowledge)) || c.provider == "test" && (!filepath.IsAbs(c.testResponse) || c.codexExecutable != "" || c.acknowledge || c.codexModel != "" || c.reviewedSHA != "") {
		return c, false
	}
	return c, true
}

func attributionRunReport(out io.Writer, state string, cases int, fingerprint string, calls, published int) int {
	return runReportWithCoverage(out, state, cases, fingerprint, calls, published, 0)
}
func runReportWithCoverage(out io.Writer, state string, cases int, fingerprint string, calls, published, withheld int) int {
	var callCount *int
	if calls >= 0 {
		callCount = &calls
	}
	if err := json.NewEncoder(out).Encode(struct {
		State         string `json:"state"`
		ProviderCases int    `json:"provider_cases"`
		WireSHA256    string `json:"wire_sha256,omitempty"`
		ProviderCalls *int   `json:"provider_calls"`
		Published     int    `json:"published_decisions"`
		Withheld      int    `json:"withheld,omitempty"`
	}{state, cases, fingerprint, callCount, published, withheld}); err != nil {
		return 1
	}
	return 0
}

// The explicit path has no automatic progress callback. Bind every selected
// JSONL file to its complete collected cursor at each publication boundary.
// A verified physical version is constant-time; otherwise hash only the
// cursor's exact EOF extent, with bounded memory and one deadline for the set.
func explicitRunSelectedJSONLProof(ctx context.Context, p *attributionRunPublication, inventory map[string]attributionsource.Entry) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, entry := range inventory {
		if entry.Agent != "codex" && entry.Agent != "claude" {
			continue // OpenCode has its own Read fingerprint check below.
		}
		source := ai.LocalActivitySource{Harness: entry.Agent, Type: "jsonl", Path: entry.SourcePath}
		id, err := p.store.SourceID(source.Harness, source.Type, source.Path)
		if err != nil {
			return errors.New("selected JSONL source changed before publication")
		}
		cursor, exists, err := p.store.Cursor(ctx, id)
		if err != nil || !exists || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize || cursor.SourceSize < 0 || cursor.Fingerprint != p.sourceHashes[id] {
			return errors.New("selected JSONL source changed before publication")
		}
		verified, err := activitycollect.VerifiedJSONLSource(ctx, p.store, source, cursor)
		if err != nil {
			return errors.New("selected JSONL source changed before publication")
		}
		if !verified {
			// Charge each fallback against its own proven cursor extent, not
			// a shared size cap; large complete files can still be verified.
			remaining := cursor.SourceSize
			if !automaticVerifiedJSONLHash(ctx, source.Path, cursor.SourceSize, cursor.Fingerprint, &remaining) {
				return errors.New("selected JSONL source changed before publication")
			}
		}
	}
	return ctx.Err()
}

// Check selected OpenCode sessions and direct-user text including committed WAL
// changes, even when the SQLite main-file cursor remains unchanged.
func explicitRunSelectedOpenCodeProof(ctx context.Context, p *attributionRunPublication, inventory map[string]attributionsource.Entry) error {
	for _, entry := range inventory {
		if entry.Agent != "opencode" {
			continue
		}
		id, err := p.store.SourceID("opencode", "sqlite", entry.SourcePath)
		if err != nil {
			return errors.New("OpenCode source changed before publication")
		}
		current, err := attributionopencode.ReadWindow(ctx, entry.SourcePath, p.selection.CohortStartUTC, p.selection.CutoffUTC)
		if err != nil || !current.Sessions[entry.NativeSessionID] || current.Fingerprint != p.sourceHashes[id] {
			return errors.New("OpenCode source changed before publication")
		}
	}
	return nil
}

// Keep the same source checks at the early gate and the final post-translation
// prewrite boundary; never let automatic runs bypass OpenCode fingerprinting.
func attributionRunSourceGate(ctx context.Context, p *attributionRunPublication, inventory map[string]attributionsource.Entry, automatic bool, callerCheck func() error) func() error {
	return func() error {
		if callerCheck != nil {
			if err := callerCheck(); err != nil {
				return err
			}
		}
		if !automatic {
			if err := explicitRunSelectedJSONLProof(ctx, p, inventory); err != nil {
				return err
			}
		}
		if p.live != nil {
			if err := p.live.VerifyPrefix(ctx, p.selection.HermesState, p.selection.CohortStartUTC, p.selection.CutoffUTC, inventory); err != nil {
				return err
			}
		}
		return explicitRunSelectedOpenCodeProof(ctx, p, inventory)
	}
}

// A pending paid usage row can only replay this exact owner-only validated
// result. Never route pending recovery through the inference entry point.
func pendingAttributionValidatedResult(path, fingerprint, model string, cases []attributionprovider.BatchCase) (portBatchRecord, error) {
	raw, err := runPrivateJSON(path)
	if err != nil {
		return portBatchRecord{}, errors.New("validated result unavailable")
	}
	var record portBatchRecord
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&record) != nil || decoder.Decode(new(any)) != io.EOF || record.WireSHA256 != fingerprint || record.Model != model || record.Invocations != 1 || record.InputTokens < 0 || record.OutputTokens < 0 {
		return portBatchRecord{}, errors.New("validated result mismatch")
	}
	response, _ := json.Marshal(struct {
		Results []attributionprovider.BatchDecision `json:"results"`
	}{record.Results})
	if _, err := attributionprovider.DecodeBatchResponse(response, cases); err != nil {
		return portBatchRecord{}, errors.New("validated result offers mismatch")
	}
	return record, nil
}

func runAttributionRun(args []string, out, diag io.Writer) int {
	return runAttributionRunScoped(args, out, diag, false)
}

func runAttributionRunScoped(args []string, out, diag io.Writer, automatic bool) int {
	return runAttributionRunScopedChecked(args, out, diag, automatic, nil)
}

func runAttributionRunScopedChecked(args []string, out, diag io.Writer, automatic bool, beforePublish func() error) int {
	return runWithSealedCatalog(args, out, diag, automatic, nil, beforePublish)
}

func runWithSealedCatalog(args []string, out, diag io.Writer, automatic bool, sealed *clockolitime.AttributionSnapshot, beforePublish func() error) int {
	c, ok := parseAttributionRun(args)
	c.prepare.sealed = sealed
	if automatic {
		c.automatic = true
		c.prepare.MatchingPolicy = attributionparity.GeneralLexicalPolicy
	}
	if !ok {
		fmt.Fprintln(diag, "Run requires an explicit complete attested local snapshot, selected source map, UTC cohort and private store/cache paths; selected Hermes requires a sealed state; Codex requires private v2 consent or reviewed input with risk acceptance")
		return 2
	}
	if c.provider == "codex" && c.reviewedSHA == "" && !c.acknowledge && !attributionRunHasConsent() {
		fmt.Fprintln(diag, "Codex inference requires one-time private history and inference consent")
		attributionRunReport(out, "consent_required", 0, "", 0, 0)
		return 1
	}
	info, err := os.Lstat(c.cacheRoot)
	if err != nil || !info.IsDir() || privatefs.Perm(c.cacheRoot, info)&0077 != 0 {
		fmt.Fprintln(diag, "Run requires an existing owner-only cache root")
		return 2
	}
	cacheLock, err := lockAttributionCache(c.cacheRoot)
	if err != nil {
		fmt.Fprintln(diag, "Private preparation cache busy or unavailable")
		attributionRunReport(out, "partial", 0, "", 0, 0)
		return 1
	}
	defer cacheLock.Close()
	// Derive a create-once workspace from the validated snapshot and every
	// selected source's current bytes. Changed activity/task/graph input gets a
	// new path while the externally named store keeps its evidence and overrides.
	snapshot, err := c.prepare.readSnapshot()
	if err != nil {
		fmt.Fprintln(diag, "Complete local time snapshot invalid")
		return 1
	}
	raw, err := os.ReadFile(c.prepare.SourceMap)
	if err != nil || len(raw) > 1<<20 {
		fmt.Fprintln(diag, "Selected source map invalid")
		return 1
	}
	var inventory map[string]attributionsource.Entry
	if json.Unmarshal(raw, &inventory) != nil || len(inventory) == 0 || len(inventory) > 2048 {
		fmt.Fprintln(diag, "Selected source map invalid")
		return 1
	}
	if (automatic || c.prepare.MatchingPolicy == attributionparity.GeneralLexicalPolicy) && c.prepare.HermesState != "" {
		for _, entry := range inventory {
			if entry.Agent == "hermes" && entry.SourcePath != "" {
				c.prepare.HermesLive = true
			}
		}
	}
	input, err := runPreparationInputs(snapshot, c.prepare, inventory)
	if err != nil {
		fmt.Fprintln(diag, "Selected source input unavailable")
		return 1
	}
	fixtureDigest := ""
	if c.provider == "test" {
		fixtureDigest, err = runAttributionTestResponseDigest(c.testResponse)
		if err != nil {
			fmt.Fprintln(diag, "Private test response unavailable")
			return 1
		}
	}
	key := sha256.Sum256([]byte(input + "\x00" + c.provider + "\x00" + c.codexModel + "\x00" + fixtureDigest))
	workspaceKey := hex.EncodeToString(key[:])[:32]
	// Preserve unsealed create-once evidence after an interruption. A retry
	// uses the first new slot, or reuses an already sealed retry slot.
	for attempt := 0; attempt < 128; attempt++ {
		name := workspaceKey
		if attempt != 0 {
			name = fmt.Sprintf("%s-%d", workspaceKey, attempt)
		}
		candidate := filepath.Join(c.cacheRoot, name)
		info, e := os.Lstat(candidate)
		if errors.Is(e, os.ErrNotExist) {
			c.prepare.Output = candidate
			break
		}
		if e != nil || !info.IsDir() || privatefs.Perm(candidate, info)&0077 != 0 {
			break
		}
		seal, e := os.Lstat(filepath.Join(candidate, "complete.json"))
		if errors.Is(e, os.ErrNotExist) {
			// An uncertain paid invocation must not be bypassed just because
			// the preparation seal disappeared. Incremental inference can use
			// a separate batch directory keyed by this workspace name.
			incrementalBatch := filepath.Join(c.cacheRoot, ".incremental-batches-v1", name, "batch")
			safeToSkip := true
			for _, evidence := range []string{
				filepath.Join(candidate, "port", "batch", ".validated-results.incomplete"),
				filepath.Join(candidate, "port", "batch", "validated-results.json"),
				filepath.Join(incrementalBatch, ".validated-results.incomplete"),
				filepath.Join(incrementalBatch, "validated-results.json"),
			} {
				if _, evidenceErr := os.Lstat(evidence); !errors.Is(evidenceErr, os.ErrNotExist) {
					safeToSkip = false
					break
				}
			}
			if !safeToSkip {
				break
			}
			continue
		}
		if e != nil || !seal.Mode().IsRegular() || privatefs.Perm(filepath.Join(candidate, "complete.json"), seal)&0077 != 0 {
			break
		}
		c.prepare.Output = candidate
		break
	}
	if c.prepare.Output == "" {
		fmt.Fprintln(diag, "No safe create-once preparation workspace available")
		attributionRunReport(out, "partial", 0, "", 0, 0)
		return 1
	}
	prepared, err := PrepareAttributionRun(context.Background(), c.prepare)
	if errors.Is(err, errNoEligibleActivity) {
		if !automatic {
			fmt.Fprintln(diag, "Advanced empty cohort requires explicit reconciliation; no publication performed")
			attributionRunReport(out, "partial", 0, "", 0, 0)
			return 1
		}
		// The caller must still recheck source and time inputs before recording
		// completion. This path never prepares a provider request or publishes.
		return attributionRunReport(out, "no_eligible_activity", 0, "", 0, 0)
	}
	if err != nil {
		fmt.Fprintln(diag, "Integrated preparation incomplete; private evidence retained for inspection")
		if automatic && len(inventory) == 1 {
			for _, entry := range inventory {
				if entry.Agent == "codex" {
					return automaticIdleDeferredSyncReport(out, 1, "source_preparation_incomplete")
				}
			}
		}
		attributionRunReport(out, "partial", 0, "", 0, 0)
		return 1
	}
	return runPreparedAttribution(c, prepared, snapshot, inventory, key, automatic, out, diag, beforePublish)
}

// All source types share wire validation, inference, reuse and publication.
func runPreparedAttribution(c attributionRunFlags, prepared AttributionRunPrepared, snapshot clockolitime.AttributionSnapshot, inventory map[string]attributionsource.Entry, key [32]byte, automatic bool, out, diag io.Writer, beforePublish func() error) int {
	wire, err := os.ReadFile(prepared.Wire)
	if err != nil {
		fmt.Fprintln(diag, "Prepared batch unavailable")
		return 1
	}
	var cases []attributionprovider.BatchCase
	if prepared.ProviderCases != 0 {
		cases, err = attributionprovider.ValidateBatchWire(wire)
		if err != nil || len(cases) != prepared.ProviderCases {
			fmt.Fprintln(diag, "Prepared batch failed exact provider validation")
			return 1
		}
	}
	// The existing store persists one invocation with at most 128 cases and
	// 8192 offers. Reject a valid but unpersistable wire before provider execution.
	offers := 0
	for _, candidate := range cases {
		if len(candidate.TaskOptions) == 0 {
			fmt.Fprintln(diag, "Prepared case exceeds durable batch capacity")
			return 1
		}
		offers += len(candidate.TaskOptions)
	}
	if offers > 8192 {
		fmt.Fprintln(diag, "Prepared request exceeds durable batch capacity")
		attributionRunReport(out, "partial", len(cases), "", 0, 0)
		return 1
	}
	hash := sha256.Sum256(wire)
	fingerprint := hex.EncodeToString(hash[:])
	ctx := context.Background()
	p, err := prepareAttributionRunPublication(ctx, c, prepared, snapshot, inventory, hex.EncodeToString(key[:]), fingerprint, cases)
	if err != nil {
		fmt.Fprintln(diag, "Exact evidence or task mapping incomplete; no provider invoked")
		attributionRunReport(out, "partial", prepared.ProviderCases, fingerprint, 0, 0)
		return 1
	}
	defer p.store.Close()
	if c.generic == nil {
		beforePublish = attributionRunSourceGate(ctx, p, inventory, automatic, beforePublish)
	} else if beforePublish == nil || beforePublish() != nil {
		return 1
	}
	inferPort := prepared.Port
	if len(cases) != 0 || automatic && len(p.input.Evidence) > 0 {
		var planErr error
		cases, fingerprint, inferPort, planErr = incrementalPlan(c, prepared, p, inventory, wire, cases, fingerprint)
		if planErr != nil {
			fmt.Fprintln(diag, "Incremental case validation incomplete; no provider invoked")
			attributionRunReport(out, "partial", prepared.ProviderCases, fingerprint, 0, 0)
			return 1
		}
	}
	if automatic && operation != nil && operation.Direct && len(cases) > 0 {
		attributionRunReport(out, "partial", 0, fingerprint, 0, 0)
		return 1
	}
	if len(cases) > 128 {
		fmt.Fprintln(diag, "Prepared request exceeds durable batch capacity")
		attributionRunReport(out, "partial", len(cases), fingerprint, 0, 0)
		return 1
	}
	if c.provider == "codex" && len(cases) != 0 && c.acknowledge && c.reviewedSHA != fingerprint {
		fmt.Fprintf(diag, "Review the entire owner-private provider wire at %s before rerunning with --reviewed-sha256\n", filepath.Join(inferPort, "batch", "provider-wire-stdin.txt"))
		attributionRunReport(out, "review_required", len(cases), fingerprint, 0, 0)
		return 1
	}
	publish := func(record portBatchRecord) (int, error) {
		// Persist measured usage as pending before the source gate, without
		// making any choice durable for a rejected physical source.
		if err := p.saveUsage(ctx, record); err != nil {
			return 0, err
		}
		if beforePublish != nil {
			if err := beforePublish(); err != nil {
				return 0, err
			}
		}
		n, err := p.publish(ctx, record, beforePublish)
		if operation != nil && err == nil && n > 0 {
			operation.Persisted = time.Now().UnixMilli()
		}
		if err != nil {
			return n, err
		}
		if n > 0 {
			for _, entry := range inventory {
				if entry.Agent == "codex" {
					if err := activitycollect.CollectLinkedCodex(ctx, p.store, entry.SourcePath); err != nil {
						return n, errors.New("native Codex resource collection incomplete")
					}
				}
			}
		}
		if p.live != nil && n > 0 {
			start, e1 := time.Parse(time.RFC3339Nano, c.prepare.CohortStartUTC)
			end, e2 := time.Parse(time.RFC3339Nano, c.prepare.CutoffUTC)
			if e1 != nil || e2 != nil || activitycollect.CollectLinkedHermes(ctx, p.store, c.prepare.HermesState, start, end) != nil {
				return n, errors.New("native resource collection incomplete")
			}
		}
		if len(p.fullCases) != 0 {
			full := record.Results
			if len(p.reused) != 0 {
				fresh := map[string]attributionprovider.BatchDecision{}
				for _, d := range full {
					fresh[d.ID] = d
				}
				full = make([]attributionprovider.BatchDecision, 0, len(p.fullCases))
				for _, candidate := range p.fullCases {
					d, ok := fresh[candidate.ID]
					if !ok {
						d = p.reused[candidate.ID]
					}
					full = append(full, d)
				}
			}
			if err := incrementalSave(c.cacheRoot, p, prepared, wire, inventory, c.prepare.HermesState, full); err != nil {
				return n, err
			}
		}
		return n, nil
	}
	if len(cases) == 0 {
		published, err := publish(portBatchRecord{})
		if err != nil {
			fmt.Fprintln(diag, "Deterministic publication incomplete")
			attributionRunReport(out, "partial", 0, fingerprint, 0, 0)
			return 1
		}
		return runReportWithCoverage(out, "complete", 0, fingerprint, 0, published, p.withheld)
	}
	// A persisted batch with a missing private response must never cause an
	// automatic second paid call. Exact durable choices suffice for publication.
	stored, exists, err := p.store.ReadAttributionBatch(ctx, p.query)
	pendingUsage := errors.Is(err, activitystore.ErrConflict)
	if err != nil {
		// Pending usage forbids a second paid invocation. The test provider
		// may decode its same owner-only fixture (part of the workspace key);
		// Codex must have its exact owner-only validated result on disk.
		if !errors.Is(err, activitystore.ErrConflict) {
			fmt.Fprintln(diag, "Persisted batch context conflicts with current inputs; no reinference")
			return 1
		}
		if c.provider == "codex" {
			path := filepath.Join(inferPort, "batch", "validated-results.json")
			info, fileErr := os.Lstat(path)
			if fileErr != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info)&0077 != 0 {
				fmt.Fprintln(diag, "Persisted batch context conflicts with current inputs; no reinference")
				return 1
			}
		}
		exists = false
	}
	if exists {
		path := filepath.Join(inferPort, "batch", "validated-results.json")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			record, err := recoverAttributionBatch(p.store, stored, cases, p.input.Tasks, fingerprint)
			if err == nil {
				var published int
				published, err = publish(record)
				if err == nil {
					return runReportWithCoverage(out, "complete", len(cases), fingerprint, 0, published, p.withheld)
				}
			}
			fmt.Fprintln(diag, "Persisted choices retained; publication recovery incomplete")
			attributionRunReport(out, "partial", len(cases), fingerprint, 0, 0)
			return 1
		} else if err != nil {
			fmt.Fprintln(diag, "Private batch result unavailable; refusing reinference")
			return 1
		}
	}
	var record portBatchRecord
	var calls int
	if pendingUsage && c.provider == "codex" {
		record, err = pendingAttributionValidatedResult(filepath.Join(inferPort, "batch", "validated-results.json"), fingerprint, c.codexModel, cases)
	} else if c.provider == "test" && len(p.reused) != 0 {
		record, calls, err = incrementalTestResponse(c, fingerprint, p.fullCases, cases)
	} else {
		if c.generic != nil && beforePublish() != nil {
			return 1
		}
		record, calls, err = runAttributionValidatedBatch(c, inferPort, fingerprint, cases)
	}
	if err != nil {
		fmt.Fprintln(diag, attributionBatchFailure(err))
		uncertainCalls := 0
		if c.provider == "codex" {
			uncertainCalls = -1 // An incomplete invocation cannot establish whether Codex ran.
		}
		attributionRunReport(out, "partial", len(cases), fingerprint, uncertainCalls, 0)
		return 1
	}
	// The existing store records usage once for this batch; exact retries are
	// idempotent even when publication of a later group fails.
	published, err := publish(record)
	if err != nil {
		fmt.Fprintln(diag, "Batch selection retained; publication incomplete")
		attributionRunReport(out, "partial", len(cases), fingerprint, calls, published)
		return 1
	}
	return runReportWithCoverage(out, "complete", len(cases), fingerprint, calls, published, p.withheld)
}
