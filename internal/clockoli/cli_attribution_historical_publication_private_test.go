package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// The private configuration is owner-only and outside Git. It names only
// label-free historical inputs and an already validated frozen response; no
// provider executable, Gold, production store, or synchronization is used.
func TestHistoricalNativePublicationPrivate(t *testing.T) {
	configPath := os.Getenv("PORT_HISTORICAL_PUBLICATION_CONFIG")
	if configPath == "" {
		t.Skip("historical publication inputs not configured")
	}
	if !filepath.IsAbs(configPath) {
		t.Fatal("private configuration must be absolute")
	}
	var cfg struct {
		Directory, StorageLogin, Destination, ActorKind, ActorID string
		SourceMap, IdentityKey, AliasKey, HermesState, Graph     string
		CohortStartUTC, CutoffUTC, FrozenOutput                  string
	}
	data, err := runPrivateJSON(configPath)
	if err != nil || json.Unmarshal(data, &cfg) != nil {
		t.Fatal("owner-only historical configuration unavailable")
	}
	paths := []string{configPath, cfg.Directory, cfg.SourceMap, cfg.IdentityKey, cfg.AliasKey, cfg.HermesState, cfg.Graph, cfg.FrozenOutput}
	for _, path := range paths {
		if !filepath.IsAbs(path) || path == "" || !historicalPrivateOutsideGit(path) {
			t.Fatal("historical input must be absolute and outside Git")
		}
	}
	originalWire, err := runPrivateJSON(filepath.Join(cfg.FrozenOutput, "batch", "provider-wire-stdin.txt"))
	if err != nil {
		t.Fatal("frozen wire unavailable")
	}
	originalCases, err := attributionprovider.ValidateBatchWire(originalWire)
	if err != nil || len(originalCases) == 0 {
		t.Fatal("frozen wire invalid")
	}
	response, err := runPrivateJSON(filepath.Join(cfg.FrozenOutput, "batch", "validated-results.json"))
	if err != nil {
		t.Fatal("frozen validated response unavailable")
	}
	var record portBatchRecord
	if json.Unmarshal(response, &record) != nil || record.Invocations != 1 || record.Model == "" || len(record.Results) != len(originalCases) {
		t.Fatal("frozen response invalid")
	}
	wireHash := sha256.Sum256(originalWire)
	fingerprint := hex.EncodeToString(wireHash[:])
	if record.WireSHA256 != fingerprint {
		t.Fatal("frozen response not bound to exact wire")
	}
	encoded, _ := json.Marshal(struct {
		Results []attributionprovider.BatchDecision `json:"results"`
	}{record.Results})
	if _, err := attributionprovider.DecodeBatchResponse(encoded, originalCases); err != nil {
		t.Fatal("frozen choices do not match offers")
	}
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal("disposable private directory unavailable")
	}
	storeDir := filepath.Join(root, "store")
	if err := os.Mkdir(storeDir, 0700); err != nil {
		t.Fatal("disposable store directory unavailable")
	}
	pConfig := AttributionRunPreparation{
		DB: filepath.Join(storeDir, "activity.sqlite"), Directory: cfg.Directory,
		StorageLogin: cfg.StorageLogin, Destination: cfg.Destination,
		ActorKind: cfg.ActorKind, ActorID: cfg.ActorID, AttestUnfiltered: true,
		SourceMap: cfg.SourceMap, IdentityKey: cfg.IdentityKey, AliasKey: cfg.AliasKey,
		HermesState: cfg.HermesState, Graph: cfg.Graph,
		Output:         filepath.Join(root, "prepared"),
		CohortStartUTC: cfg.CohortStartUTC, CutoffUTC: cfg.CutoffUTC,
	}
	ctx := context.Background()
	prepared, err := PrepareAttributionRun(ctx, pConfig)
	if err != nil {
		t.Fatal("historical collection or preparation incomplete")
	}
	wire, err := runPrivateJSON(prepared.Wire)
	if err != nil || !bytes.Equal(wire, originalWire) {
		t.Fatal("regenerated historical wire differs from frozen wire")
	}
	cases, err := attributionprovider.ValidateBatchWire(wire)
	if err != nil || len(cases) != len(originalCases) || prepared.ProviderCases != len(cases) {
		t.Fatal("historical case count differs")
	}
	snapshot, err := clockolitime.LoadDirectory(cfg.Directory, cfg.StorageLogin, clockolitime.Complete)
	if err != nil {
		t.Fatal("historical complete time snapshot unavailable")
	}
	mapData, err := runPrivateJSON(cfg.SourceMap)
	if err != nil {
		t.Fatal("historical source inventory unavailable")
	}
	var inventory map[string]attributionsource.Entry
	if json.Unmarshal(mapData, &inventory) != nil || len(inventory) == 0 {
		t.Fatal("historical source inventory invalid")
	}
	for _, source := range inventory {
		if source.Agent == "codex" && !historicalPrivateOutsideGit(source.SourcePath) {
			t.Fatal("historical native source must be outside Git")
		}
	}
	flags := attributionRunFlags{prepare: pConfig, provider: "codex", codexModel: record.Model}
	publication, err := prepareAttributionRunPublication(ctx, flags, prepared, snapshot, inventory, fingerprint, fingerprint, cases)
	if err != nil {
		t.Fatal("exact native alias-to-collected-evidence mapping infeasible")
	}
	defer publication.store.Close()
	if len(publication.input.Evidence) == 0 {
		t.Fatal("no native aliases mapped")
	}
	selectedCases, abstainedCases := 0, 0
	for _, result := range record.Results {
		if len(result.SelectedTaskIDs) == 0 {
			abstainedCases++
		} else {
			selectedCases++
		}
	}
	baseline := publication.input
	baseline.Results = record.Results
	expected, err := TranslatePortDecisions(publication.store, baseline)
	if err != nil {
		t.Fatal("historical choices cannot be translated")
	}
	selected, abstained := 0, 0
	for _, row := range expected {
		if row.Outcome == "linked" {
			selected++
		} else if row.Outcome == "abstained" {
			abstained++
		}
	}
	fault, err := sql.Open("sqlite", pConfig.DB)
	if err != nil {
		t.Fatal("disposable store unavailable")
	}
	if _, err := fault.Exec(`create trigger historical_publication_fault before insert on reconciliation_decisions begin select raise(abort,'injected'); end`); err != nil {
		t.Fatal("publication fault setup failed")
	}
	if _, err := publication.publish(ctx, record); err == nil {
		t.Fatal("publication fault did not stop decisions")
	}
	var usage, decisions int
	if err := fault.QueryRow(`select count(*) from attribution_usage where id=?`, publication.query.ID).Scan(&usage); err != nil || usage != 1 {
		t.Fatal("validated historical usage not durable exactly once")
	}
	if err := fault.QueryRow(`select count(*) from reconciliation_decisions`).Scan(&decisions); err != nil || decisions != 0 {
		t.Fatal("failed publication wrote decisions")
	}
	if _, err := fault.Exec(`drop trigger historical_publication_fault`); err != nil {
		t.Fatal("publication fault removal failed")
	}
	if err := fault.Close(); err != nil {
		t.Fatal("disposable SQL connection close failed")
	}
	if err := publication.store.Close(); err != nil {
		t.Fatal("disposable store close failed")
	}
	publication, err = prepareAttributionRunPublication(ctx, flags, prepared, snapshot, inventory, fingerprint, fingerprint, cases)
	if err != nil {
		t.Fatal("native mapping failed after restart")
	}
	defer publication.store.Close()
	stored, exists, err := publication.store.ReadAttributionBatch(ctx, publication.query)
	if err != nil || !exists || len(stored.Cases) != len(cases) {
		t.Fatal("durable historical choices missing after restart")
	}
	recovered, err := recoverAttributionBatch(publication.store, stored, cases, publication.input.Tasks, fingerprint)
	if err != nil {
		t.Fatal("durable historical choices could not be recovered")
	}
	for i := range recovered.Results {
		if recovered.Results[i].ID != record.Results[i].ID || !equalStringSets(recovered.Results[i].SelectedTaskIDs, record.Results[i].SelectedTaskIDs) {
			t.Fatal("recovered choice differs from historical response")
		}
	}
	published, err := publication.publish(ctx, recovered)
	if err != nil {
		t.Fatal("historical publication retry failed")
	}
	again, err := publication.publish(ctx, recovered)
	if err != nil || again != published {
		t.Fatal("historical publication replay failed")
	}
	if published != len(expected) {
		t.Fatal("historical publication count differs from translated offers")
	}
	for _, row := range expected {
		got, found, err := publication.store.ReconciliationDecision(ctx, row)
		if err != nil || !found || got.ID != row.ID || got.Outcome != row.Outcome || len(got.Links) != len(row.Links) {
			t.Fatal("historical decision or abstention not recovered exactly")
		}
		if row.Outcome == "linked" && (len(got.Links) != 1 || got.Links[0] != row.TaskID) {
			t.Fatal("historical task link not candidate-scoped")
		}
	}
	check, err := sql.Open("sqlite", pConfig.DB)
	if err != nil {
		t.Fatal("disposable store readback unavailable")
	}
	defer check.Close()
	if err := check.QueryRow(`select count(*) from attribution_usage where id=?`, publication.query.ID).Scan(&usage); err != nil || usage != 1 {
		t.Fatal("historical usage duplicated on retry")
	}
	var links int
	if err := check.QueryRow(`select count(*) from reconciliation_links`).Scan(&links); err != nil || links != selected {
		t.Fatal("historical links duplicated on retry")
	}
	// Candidate-scoped manual exclusion takes precedence over the frozen model
	// choice without altering the outbox or its one measured usage event.
	var overridden bool
	for _, row := range expected {
		if row.Outcome != "linked" {
			continue
		}
		contextID := publication.store.ScopedID("port-override-v4", publication.input.ScopeID, row.EvidenceID)
		choice := publication.store.ScopedID("port-override-abstain-v4", contextID, row.CandidateID)
		if err := publication.store.SetAttributionCandidateOverride(ctx, contextID, row.CandidateID, choice); err != nil {
			t.Fatal("historical override setup failed")
		}
		if _, err := publication.publish(ctx, recovered); err != nil {
			t.Fatal("historical override retry failed")
		}
		var abstainedTarget, linkedTarget int
		if err := check.QueryRow(`select count(*) from reconciliation_decisions where evidence_id=? and task_id=? and outcome='abstained'`, row.EvidenceID, row.TaskID).Scan(&abstainedTarget); err != nil || abstainedTarget != 1 {
			t.Fatal("manual exclusion did not supersede historical model link")
		}
		if err := check.QueryRow(`select count(*) from reconciliation_decisions where evidence_id=? and task_id=? and outcome='linked'`, row.EvidenceID, row.TaskID).Scan(&linkedTarget); err != nil || linkedTarget != 0 {
			t.Fatal("stale historical link survived manual exclusion")
		}
		overridden = true
		break
	}
	if !overridden {
		t.Log("historical response has no linked pair; override branch not exercised")
	}
	if err := check.QueryRow(`select count(*) from attribution_usage where id=?`, publication.query.ID).Scan(&usage); err != nil || usage != 1 {
		t.Fatal("historical override duplicated usage")
	}
	t.Logf("native_mapped=%d cases=%d selected_cases=%d abstained_cases=%d linked_pairs=%d abstained_pairs=%d published=%d usage=%d override=%t", len(publication.input.Evidence), len(cases), selectedCases, abstainedCases, selected, abstained, published, usage, overridden)
}

func historicalPrivateOutsideGit(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	info, err := os.Stat(real)
	if err != nil || privatefs.Perm(real, info)&0077 != 0 {
		return false
	}
	for dir := real; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return false
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	repo, err := filepath.EvalSymlinks(filepath.Join(cwd, "..", ".."))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(repo, real)
	return err == nil && rel != "." && (rel == ".." || len(rel) > 3 && rel[:3] == ".."+string(filepath.Separator))
}

func equalStringSets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, v := range a {
		seen[v]++
	}
	for _, v := range b {
		seen[v]--
		if seen[v] < 0 {
			return false
		}
	}
	return true
}
