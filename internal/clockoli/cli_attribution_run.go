package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
)

type attributionRunFlags struct {
	prepare                                                                     AttributionRunPreparation
	cacheRoot, provider, codexExecutable, codexModel, reviewedSHA, testResponse string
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
	if f.Parse(args) != nil || f.NArg() != 0 || !c.complete || !c.prepare.AttestUnfiltered {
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
	}{state, cases, fingerprint, callCount, published}); err != nil {
		return 1
	}
	return 0
}

func runAttributionRun(args []string, out, diag io.Writer) int {
	return runAttributionRunScoped(args, out, diag, false)
}

func runAttributionRunScoped(args []string, out, diag io.Writer, automatic bool) int {
	c, ok := parseAttributionRun(args)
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
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		fmt.Fprintln(diag, "Run requires an existing owner-only cache root")
		return 2
	}
	// Derive a create-once workspace from the validated snapshot and every
	// selected source's current bytes. Changed activity/task/graph input gets a
	// new path while the externally named store keeps its evidence and overrides.
	snapshot, err := clockolitime.LoadDirectory(c.prepare.Directory, c.prepare.StorageLogin, clockolitime.Complete)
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
		if e != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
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
		if e != nil || !seal.Mode().IsRegular() || seal.Mode().Perm()&0077 != 0 {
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
		attributionRunReport(out, "partial", 0, "", 0, 0)
		return 1
	}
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
	inferPort := prepared.Port
	if len(cases) != 0 {
		var planErr error
		cases, fingerprint, inferPort, planErr = incrementalPlan(c, prepared, p, inventory, wire, cases, fingerprint)
		if planErr != nil {
			fmt.Fprintln(diag, "Incremental case validation incomplete; no provider invoked")
			attributionRunReport(out, "partial", prepared.ProviderCases, fingerprint, 0, 0)
			return 1
		}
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
		for _, entry := range inventory {
			if entry.Agent != "opencode" {
				continue
			}
			id, sourceErr := p.store.SourceID("opencode", "sqlite", entry.SourcePath)
			if sourceErr != nil {
				return 0, errors.New("OpenCode source changed before publication")
			}
			current, sourceErr := attributionopencode.Read(ctx, entry.SourcePath)
			if sourceErr != nil || !current.Sessions[entry.NativeSessionID] || current.Fingerprint != p.sourceHashes[id] {
				return 0, errors.New("OpenCode source changed before publication")
			}
		}
		n, err := p.publish(ctx, record)
		if err != nil {
			return n, err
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
		return attributionRunReport(out, "complete", 0, fingerprint, 0, published)
	}
	// A persisted batch with a missing private response must never cause an
	// automatic second paid call. Exact durable choices suffice for publication.
	stored, exists, err := p.store.ReadAttributionBatch(ctx, p.query)
	if err != nil {
		fmt.Fprintln(diag, "Persisted batch context conflicts with current inputs")
		return 1
	}
	if exists {
		path := filepath.Join(inferPort, "batch", "validated-results.json")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			record, err := recoverAttributionBatch(p.store, stored, cases, p.input.Tasks, fingerprint)
			if err == nil {
				var published int
				published, err = publish(record)
				if err == nil {
					return attributionRunReport(out, "complete", len(cases), fingerprint, 0, published)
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
	if c.provider == "test" && len(p.reused) != 0 {
		record, calls, err = incrementalTestResponse(c, fingerprint, p.fullCases, cases)
	} else {
		record, calls, err = runAttributionValidatedBatch(c, inferPort, fingerprint, cases)
	}
	if err != nil {
		fmt.Fprintln(diag, attributionBatchFailure(err))
		uncertainCalls := 0
		if c.provider == "codex" {
			uncertainCalls = -1 // An incomplete invocation cannot establish whether Codex ran.
		}
		attributionRunReport(out, "partial", prepared.ProviderCases, fingerprint, uncertainCalls, 0)
		return 1
	}
	// The existing store records usage once for this batch; exact retries are
	// idempotent even when publication of a later group fails.
	published, err := publish(record)
	if err != nil {
		fmt.Fprintln(diag, "Batch selection retained; publication incomplete")
		attributionRunReport(out, "partial", prepared.ProviderCases, fingerprint, calls, published)
		return 1
	}
	return attributionRunReport(out, "complete", prepared.ProviderCases, fingerprint, calls, published)
}
