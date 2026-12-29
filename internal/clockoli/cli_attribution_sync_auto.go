package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
	"github.com/pelletier/go-toml/v2"
)

// Immutable owner-only inputs preserve run's exact hashing and replay contract.
func automaticPrivateInput(root, name string, body []byte) (string, error) {
	path := filepath.Join(root, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = f.Write(body)
		if err == nil {
			err = f.Sync()
		}
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			os.Remove(path)
			return "", err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() != int64(len(body)) {
		return "", errors.New("unsafe private input")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, body) {
		return "", errors.New("private input changed")
	}
	return path, nil
}

func automaticCodexModel() (string, error) {
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".codex")
	}
	raw, err := os.ReadFile(filepath.Join(root, "config.toml"))
	if errors.Is(err, os.ErrNotExist) {
		return attributionprovider.CodexCLIDefaultModel, nil
	}
	if err != nil || len(raw) > 1<<20 {
		return "", errors.New("Codex model unavailable")
	}
	var config struct {
		Model string `toml:"model"`
	}
	if toml.Unmarshal(raw, &config) != nil {
		return "", errors.New("Codex model unavailable")
	}
	if config.Model == "" {
		return attributionprovider.CodexCLIDefaultModel, nil
	}
	if len(config.Model) > 64 || strings.IndexFunc(config.Model, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", errors.New("Codex model unavailable")
	}
	return config.Model, nil
}

func automaticEmptyHermesState(path string) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 {
			return errors.New("unsafe Hermes state")
		}
		if err := ai.CheckHermesSourceSealed(path); err != nil {
			return err
		}
		// An existing placeholder must remain empty. It cannot stand in for
		// a missing live source or an accidentally copied historical database.
		db, err := sql.Open("sqlite", path)
		if err != nil {
			return err
		}
		defer db.Close()
		for _, table := range []string{"sessions", "messages"} {
			var count int
			if err := db.QueryRow("select count(*) from " + table).Scan(&count); err != nil || count != 0 {
				return errors.New("nonempty or invalid Hermes placeholder")
			}
		}
		return ai.CheckHermesSourceSealed(path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	_, err = db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`)
	if e := db.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	return os.Chmod(path, 0600)
}

// Recheck absence at the point of creating/reusing a placeholder. Discovery
// failures and late arrivals both fail closed instead of hiding live work.
func automaticHermesState(ctx context.Context, root string, sources []ai.LocalActivitySource, discover func(context.Context) ([]ai.LocalActivitySource, error)) (string, error) {
	if len(sources) != 0 {
		if len(sources) != 1 || sources[0].Harness != "hermes" || sources[0].Type != "sqlite" || !filepath.IsAbs(sources[0].Path) {
			return "", errAutomaticHermesSeal
		}
		again, e := discover(ctx)
		if e != nil || !reflect.DeepEqual(again, sources) || ctx.Err() != nil {
			return "", errAutomaticHermesSeal
		}
		info, e := os.Lstat(sources[0].Path)
		if e != nil || !info.Mode().IsRegular() {
			return "", errAutomaticHermesSeal
		}
		return sources[0].Path, nil
	}
	again, err := discover(ctx)
	if err != nil || len(again) != 0 || ctx.Err() != nil {
		return "", errAutomaticHermesSeal
	}
	state := filepath.Join(root, "empty-hermes.sqlite")
	if err := automaticEmptyHermesState(state); err != nil {
		return "", err
	}
	// Creating or checking the placeholder can take long enough for a live
	// database to appear after the first empty inventory. Do not return it in
	// that case; absence cannot be pinned across a concurrent creation.
	again, err = discover(ctx)
	if err != nil || len(again) != 0 || ctx.Err() != nil {
		return "", errAutomaticHermesSeal
	}
	return state, nil
}

var selectedHermesState = automaticHermesState

func runAutomaticAttributionSync(t clockolitime.TransportSnapshot, consentPath string, out, diag io.Writer) int {
	return runAutomaticAttributionSyncSelected(t, consentPath, collectionReport{}, map[string]bool{"codex": true, "claude": true, "hermes": true, "opencode": true}, 0, out, diag)
}

func runAutomaticAttributionSyncSelected(t clockolitime.TransportSnapshot, consentPath string, collected collectionReport, selected map[string]bool, deferred int, out, diag io.Writer, session ...string) int {
	partial := func(reason string) int {
		return attributionResult(out, diag, attributionSyncReport("partial", reason), 1)
	}
	c, err := automaticSyncScope(t)
	if err != nil || !filepath.IsAbs(t.Directory) {
		return partial("time_scope_ambiguous")
	}
	root := filepath.Dir(consentPath)
	graphBytes, err := clockolitime.VerifiedRelationshipGraph(t)
	if err != nil {
		return partial("graph_unavailable")
	}
	graphDigest := sha256.Sum256(graphBytes)
	graph, err := automaticPrivateInput(root, "graph-"+hex.EncodeToString(graphDigest[:])+".json", graphBytes)
	if err != nil {
		return partial("graph_unavailable")
	}
	if len(selected) == 0 {
		return automaticDeferredSyncReport(out, deferred)
	}
	allowed := map[string]bool(nil)
	if len(collected.Harnesses) != 0 {
		var excluded int
		allowed, excluded, err = automaticSelectedCursors(context.Background(), root, collected, selected)
		if err != nil {
			return partial("source_selection_changed")
		}
		deferred += excluded
		if len(session) > 0 && session[0] != "" {
			// A diagnostic may narrow ordinary matching to one verified direct
			// thread. A selector can never supply a path, a task or a decision.
			var key string
			for k := range allowed {
				path, ok := strings.CutPrefix(k, "codex\x00")
				if !ok {
					continue
				}
				meta, e := ai.ReadLocalCodexContext(context.Background(), ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path})
				if e != nil || meta.Delegated || meta.SessionID != session[0] {
					continue
				}
				if key != "" {
					return partial("ambiguous_codex_source")
				}
				key = k
			}
			if key == "" {
				return partial("selected_codex_source_unavailable")
			}
			deferred += len(allowed) - 1
			allowed = map[string]bool{key: true}
		}
		for harness := range selected {
			found := false
			for key := range allowed {
				if strings.HasPrefix(key, harness+"\x00") {
					found = true
					break
				}
			}
			if !found {
				delete(selected, harness)
			}
		}
		if len(selected) == 0 {
			return automaticDeferredSyncReport(out, deferred)
		}
	}
	var hermesSources []ai.LocalActivitySource
	if selected["hermes"] {
		hermesSources, err = ai.LocalHermesSQLiteSources(context.Background())
		if err != nil {
			return partial("hermes_discovery_unavailable")
		}
	}
	state := ""
	if len(hermesSources) != 0 && selected["hermes"] && allowed == nil {
		return partial("hermes_collection_required")
	}
	if len(hermesSources) != 0 && selected["hermes"] {
		// A present but incomplete source is retryable; never represent it
		// with an empty synthetic state or mark it complete.
		state, err = selectedHermesState(context.Background(), root, hermesSources, ai.LocalHermesSQLiteSources)
		if err != nil {
			// Discovery can change after collection. Defer only the affected source.
			deferred += deferSelectedHermes(allowed, hermesSources)
			delete(selected, "hermes")
			state = ""
			if len(selected) == 0 {
				return automaticDeferredSyncReport(out, deferred)
			}
		}
	} else if selected["hermes"] && len(hermesSources) == 0 {
		// Absence is checked again before building a source map, but creates
		// no on-disk substitute for a real Hermes history.
		again, e := ai.LocalHermesSQLiteSources(context.Background())
		if e != nil || len(again) != 0 {
			return partial("hermes_discovery_changed")
		}
	}
	// Bind completion to the validated time catalog and inference identity, not
	// to the transport generation directory (which can change on replay).
	model, err := automaticCodexModel()
	if err != nil {
		return partial("codex_model_unavailable")
	}
	executable, err := exec.LookPath("codex")
	if err != nil {
		return partial("codex_cli_unavailable")
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return partial("codex_cli_unavailable")
	}
	progressScope := append(automaticMatchingProgressScope(t, c, executable, model), hex.EncodeToString(graphDigest[:]))
	var progress *automaticProgress
	if allowed != nil {
		var skip func(string)
		if operation != nil && len(selected) == 1 && selected["codex"] {
			skip = func(id string) {
				deferred++
				operation.Growing++
				if operation.fresh[id] > 0 {
					operation.Missed++
				}
			}
		}
		progress, err = automaticInventory(context.Background(), root, progressScope, allowed, state, skip, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
		// A malformed OpenCode part can leave a complete metadata cursor.
		// Isolate that text projection before admitting unaffected peers.
		if err != nil && selected["opencode"] && len(selected) > 1 {
			for key := range allowed {
				if strings.HasPrefix(key, "opencode\x00") {
					delete(allowed, key)
					deferred++
				}
			}
			delete(selected, "opencode")
			progress, err = newAutomaticProgress(context.Background(), root, progressScope, allowed, state, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
		}
		if err != nil {
			return partial("source_selection_changed")
		}
		defer progress.close()
	}
	batch := automaticAttributionBatch{
		transport: t, root: root, collected: collected, selected: selected, diag: diag, flags: c,
		graph: graph, state: state, model: model, executable: executable, progressScope: progressScope,
		checkHermesAbsence: selected["hermes"] && len(hermesSources) == 0,
	}
	if progress != nil && state != "" {
		key := "hermes\x00" + state
		batches, extra, selectErr := automaticHermesEntries(context.Background(), state, c.prepare, progress)
		if selectErr == nil {
			for batchNumber, entries := range batches {
				if operation != nil && operation.responsive && batchNumber > 0 {
					return automaticIdleDeferredSyncReport(out, deferred+extra, "sources_deferred_retryable")
				}
				single := batch
				single.selected = map[string]bool{"hermes": true}
				single.sqliteEntries = entries
				scope := map[string]bool{key: true}
				one, e := newAutomaticProgress(context.Background(), root, progressScope, scope, state, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
				if e != nil {
					return partial("source_selection_changed")
				}
				extra -= len(entries)
				var result bytes.Buffer
				code := single.run(deferred+len(allowed)-1+extra, &result, one, scope, key)
				one.close()
				var report struct {
					State     string `json:"state"`
					Reason    string `json:"reason"`
					Calls     *int   `json:"provider_calls"`
					Cases     int    `json:"provider_cases"`
					Published int    `json:"published_decisions"`
				}
				if json.Unmarshal(result.Bytes(), &report) != nil || report.Calls == nil || *report.Calls != 0 || report.Cases != 0 || report.Published != 0 || report.Reason != "sources_deferred_retryable" || report.State != "partial" {
					_, _ = out.Write(result.Bytes())
					return code
				}
			}
		}
		if selectErr != nil {
			deferred++
		}
		delete(selected, "hermes")
		delete(allowed, key)
		delete(progress.sourceInputs, key)
		delete(progress.fingerprints, key)
		batch.state = ""
		if len(allowed) == 0 {
			if deferred != 0 {
				return automaticIdleDeferredSyncReport(out, deferred, "sources_deferred_retryable")
			}
			return attributionRunReport(out, "complete", 0, "", 0, 0)
		}
	}
	if progress != nil && len(selected) == 1 && (selected["claude"] || selected["opencode"]) {
		// Empty historical inventories must not occupy a batch. Retain every
		// source for ownership checks if even one new instruction is present.
		present, absent, e := automaticWindowSourceSchedule(context.Background(), progress, allowed, c.prepare.CohortStartUTC, c.prepare.CutoffUTC)
		if e == nil && len(present) == 0 {
			return automaticIdleDeferredSyncReport(out, deferred+absent, "sources_deferred_retryable")
		}
	}
	if progress != nil && len(selected) == 1 && selected["codex"] {
		// Collector completion is not matching completion. Sources without
		// observations in this activity window stay explicitly deferred; do
		// not spend a native-mapper slot or write a permanent done marker.
		matchingAllowed, noWindow, err := automaticWindowSourceSchedule(context.Background(), progress, allowed, c.prepare.CohortStartUTC, c.prepare.CutoffUTC)
		if err != nil {
			return partial("source_selection_changed")
		}
		deferred += noWindow
		if len(matchingAllowed) == 0 {
			return automaticIdleDeferredSyncReport(out, deferred, "sources_deferred_retryable")
		}

		return automaticCodexPasses(out, matchingAllowed, progress, deferred, func(key string, pending int, output io.Writer) int {
			scope := map[string]bool{key: true}
			// An earlier idle pass can import a new catalog before it finds
			// zero cases. Bind this attempt to the current index and catalog,
			// while requiring the original collected cursor and file revision.
			one, e := newAutomaticProgress(context.Background(), root, progressScope, scope, state, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
			if e != nil {
				return automaticIdleDeferredSyncReport(output, -1, "sources_deferred_retryable")
			}
			defer one.close()
			if one.sourceInputs[key] != progress.sourceInputs[key] {
				return automaticIdleDeferredSyncReport(output, -1, "sources_deferred_retryable")
			}
			return batch.run(pending, output, one, scope, key)
		})
	}
	return batch.run(deferred, out, progress, allowed, "")
}

type automaticAttributionBatch struct {
	sqliteEntries                         map[string]attributionsource.Entry
	transport                             clockolitime.TransportSnapshot
	collected                             collectionReport
	selected                              map[string]bool
	diag                                  io.Writer
	flags                                 attributionRunFlags
	root, graph, state, model, executable string
	progressScope                         []any
	checkHermesAbsence                    bool
}

func (batch automaticAttributionBatch) run(deferred int, out io.Writer, progress *automaticProgress, allowed map[string]bool, only string) int {
	t, root, collected, selected, diag, c := batch.transport, batch.root, batch.collected, batch.selected, batch.diag, batch.flags
	graph, state, model, executable, progressScope := batch.graph, batch.state, batch.model, batch.executable, batch.progressScope

	// Only a known pre-provider, single-source failure is safe to skip.
	// Never infer that a provider was idle from a missing call count.
	beforeRun := true
	partial := func(reason string) int {
		if beforeRun && only != "" && (reason == "source_map_changed" || reason == "source_map_incomplete" || reason == "source_selection_changed") {
			return automaticIdleDeferredSyncReport(out, -1, "sources_deferred_retryable")
		}
		return attributionResult(out, diag, attributionSyncReport("partial", reason), 1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), automaticSourceMapDeadline)
	defer cancel()
	// Completion markers, not a UTC-day shift, advance the backlog after a
	// successful publication. Keep the old shift only for diagnostic callers.
	shift := int((time.Now().UTC().Unix() / 86400) * 32)
	var completed func(attributionsource.Entry) (bool, error)
	if progress != nil {
		completed = progress.done
	}
	mapRoot := ""
	mapBudget := int64(32 << 20)
	if progress != nil {
		mapRoot = progress.root
		mapBudget = automaticSourceMapWorkLimit
	}
	mapLimit := 32
	if len(selected) == 1 && selected["codex"] {
		// Keep the native mapping budget isolated to one physical source.
		// Rotating recent-first selection below must not wait for every aged
		// historical file before admitting current activity.
		mapLimit = 1
	}
	inventory := batch.sqliteEntries
	var extra int
	var err error
	if inventory == nil {
		inventory, extra, err = automaticSelectedSourceMapCursorProgress(ctx, state, mapBudget, selected, mapLimit, allowed, shift, completed, mapRoot, c.prepare.CohortStartUTC, c.prepare.CutoffUTC)
	}
	if extra < 0 {
		// The deadline left native SQLite session cardinality unknown.
		deferred = -1
	} else {
		deferred += extra
	}
	claudeOwnershipBlocked := false
	if err == nil && progress != nil && selected["claude"] {
		ownershipCtx, cancelOwnership := context.WithTimeout(context.Background(), 10*time.Second)
		filtered, blocked, e := automaticFilterClaudeNativeOwnership(ownershipCtx, progress, allowed, inventory)
		cancelOwnership()
		if e != nil {
			return partial("source_map_incomplete")
		}
		removed := len(inventory) - len(filtered)
		inventory = filtered
		claudeOwnershipBlocked = blocked || removed != 0
		if blocked {
			deferred = -1
		} else if deferred >= 0 {
			deferred += removed
		}
	}
	if err == nil && progress != nil {
		// Complete only sources the native reader proved to have zero eligible
		// records. A metadata-only source must not occupy the backlog forever.
		emptyAllowed := allowed
		if claudeOwnershipBlocked {
			emptyAllowed = make(map[string]bool, len(allowed))
			for key, enabled := range allowed {
				if !strings.HasPrefix(key, "claude\x00") {
					emptyAllowed[key] = enabled
				}
			}
		}
		empty, e := automaticEmptySourceMapEntries(context.Background(), progress, emptyAllowed)
		if e != nil {
			return partial("source_map_incomplete")
		}
		if claudeOwnershipBlocked {
			for alias, entry := range empty {
				if entry.Agent == "claude" {
					delete(empty, alias)
				}
			}
		}
		if len(empty) != 0 {
			again, _, e := automaticSelectedCursors(context.Background(), root, collected, selected, only)
			if e != nil || !reflect.DeepEqual(again, allowed) || !automaticClaudeOwnershipCurrent(progress, allowed, nil, selected["claude"] && !claudeOwnershipBlocked) || progress.commit(empty) != nil {
				return partial("source_selection_changed")
			}
			if deferred >= 0 && len(empty) <= extra {
				deferred -= len(empty)
			}
		}
	}
	if err == nil && len(inventory) == 0 && deferred == 0 && progress != nil && len(allowed) != 0 {
		again, _, e := automaticSelectedCursors(context.Background(), root, collected, selected, only)
		if e != nil || !reflect.DeepEqual(again, allowed) {
			return partial("source_selection_changed")
		}
		fresh, e := newAutomaticProgress(context.Background(), root, progressScope, allowed, state, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
		if e != nil || fresh == nil {
			return partial("source_selection_changed")
		}
		unchanged := reflect.DeepEqual(fresh.fingerprints, progress.fingerprints)
		fresh.close()
		if !unchanged || !automaticClaudeOwnershipCurrent(progress, allowed, nil, selected["claude"]) {
			return partial("source_selection_changed")
		}
		sealed, e := clockolitime.LoadTransport(filepath.Dir(t.Directory), filepath.Base(t.Directory))
		if e != nil || !reflect.DeepEqual(sealed, t) {
			return partial("time_snapshot_changed")
		}
		return attributionRunReport(out, "complete", 0, "", 0, 0)
	}
	if err == nil && len(inventory) == 0 && deferred != 0 {
		return automaticIdleDeferredSyncReport(out, deferred, "sources_deferred_retryable")
	}
	if err != nil || len(inventory) == 0 {
		return partial("source_map_incomplete")
	}
	hermesSelected := false
	for _, entry := range inventory {
		hermesSelected = hermesSelected || entry.Agent == "hermes"
	}
	if !hermesSelected {
		state = ""
	}
	if len(collected.Harnesses) != 0 {
		again, _, e := automaticSelectedCursors(context.Background(), root, collected, selected, only)
		if e != nil || !reflect.DeepEqual(again, allowed) {
			return partial("source_selection_changed")
		}
	}
	raw, err := json.Marshal(inventory)
	if err != nil {
		return partial("source_map_incomplete")
	}
	digest := sha256.Sum256(raw)
	sourceMap, err := automaticPrivateInput(root, "source-map-"+hex.EncodeToString(digest[:])+".json", raw)
	if err != nil {
		return partial("source_map_incomplete")
	}
	// Replay the sealed completion immediately before handing its directory to
	// the advanced run's own complete-snapshot validator.
	nonce := filepath.Base(t.Directory)
	again, err := clockolitime.LoadTransport(filepath.Dir(t.Directory), nonce)
	if err != nil || !reflect.DeepEqual(again.Snapshot, t.Snapshot) || again.Repository != t.Repository || len(again.Actors) != 1 || again.Actors[0] != t.Actors[0] || !bytes.Equal(again.RelationshipMetadata, t.RelationshipMetadata) {
		return partial("time_snapshot_changed")
	}
	c.prepare.DB = filepath.Join(root, "activity.sqlite")
	c.prepare.SourceMap = sourceMap
	c.prepare.IdentityKey = filepath.Join(root, "identity.key")
	c.prepare.AliasKey = filepath.Join(root, "alias.key")
	c.prepare.HermesState = state
	c.prepare.Graph = graph
	c.cacheRoot = filepath.Join(root, "cache")
	c.codexExecutable = executable
	c.codexModel = model
	args := []string{"--db", c.prepare.DB, "--directory", c.prepare.Directory, "--source-map", c.prepare.SourceMap, "--identity-key", c.prepare.IdentityKey, "--alias-key", c.prepare.AliasKey, "--graph", c.prepare.Graph, "--cache-root", c.cacheRoot, "--storage-login", c.prepare.StorageLogin, "--destination", c.prepare.Destination, "--actor-kind", c.prepare.ActorKind, "--actor-id", c.prepare.ActorID, "--cohort-start-utc", c.prepare.CohortStartUTC, "--cutoff-utc", c.prepare.CutoffUTC, "--complete", "--attest-unfiltered", "--provider", "codex", "--codex-executable", c.codexExecutable, "--codex-model", c.codexModel}
	if state == "" && batch.checkHermesAbsence {
		again, e := ai.LocalHermesSQLiteSources(context.Background())
		if e != nil || len(again) != 0 {
			return partial("hermes_discovery_changed")
		}
	}
	if state != "" {
		args = append(args, "--hermes-state", state)
	}
	if len(collected.Harnesses) != 0 {
		again, _, e := automaticSelectedCursors(context.Background(), root, collected, selected, only)
		if e != nil || !reflect.DeepEqual(again, allowed) {
			return partial("source_selection_changed")
		}
	}
	if state != "" && batch.sqliteEntries == nil && ai.CheckHermesSourceSealed(state) != nil {
		return partial("sealed_hermes_unavailable")
	}
	if progress != nil {
		if !automaticFrozenSourceMap(context.Background(), progress, inventory) {
			return partial("source_map_changed")
		}
		// OpenCode's SQLite main/WAL may change without moving its collector
		// cursor. Recheck every selected source's physical and keyed inputs
		// before starting a provider run, not only after it returns.
		fresh, e := newAutomaticProgress(context.Background(), root, progressScope, allowed, state, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
		if e != nil || fresh == nil {
			return partial("source_selection_changed")
		}
		unchanged := reflect.DeepEqual(fresh.sourceInputs, progress.sourceInputs) && reflect.DeepEqual(fresh.fingerprints, progress.fingerprints)
		fresh.close()
		if !unchanged {
			return partial("source_selection_changed")
		}
	} else if again, _, e := automaticSelectedSourceMapProgress(context.Background(), state, 32<<20, selected, 32, allowed, shift, completed); e != nil || !reflect.DeepEqual(again, inventory) {
		return partial("source_map_changed")
	}
	claudeInInventory := false
	for _, entry := range inventory {
		claudeInInventory = claudeInInventory || entry.Agent == "claude"
	}
	var result bytes.Buffer
	beforeRun = false
	code := runWithSealedCatalog(args, &result, diag, true, &t.Snapshot, func() error {
		// Advanced run publishes before returning. The collector cursor may
		// still name old bytes if a selected Codex/Claude file changed during
		// inference, so recheck physical sources at this boundary as well.
		if len(collected.Harnesses) != 0 {
			again, _, err := automaticSelectedCursors(context.Background(), root, collected, selected, only)
			if err != nil || !reflect.DeepEqual(again, allowed) {
				return errAutomaticSourceMap
			}
		}
		if progress != nil {
			if !automaticFrozenSourceMap(context.Background(), progress, inventory) {
				return errAutomaticSourceMap
			}
			fresh, err := newAutomaticProgress(context.Background(), root, progressScope, allowed, state, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
			if err != nil || fresh == nil {
				return errAutomaticSourceMap
			}
			unchanged := reflect.DeepEqual(fresh.sourceInputs, progress.sourceInputs)
			fresh.close()
			if !unchanged {
				return errAutomaticSourceMap
			}
		}
		// Claude discovery is scoped to selected Claude identities. Unrelated
		// Claude uncertainty cannot block an independently selected Codex file.
		if !automaticClaudeOwnershipCurrent(progress, allowed, inventory, claudeInInventory) {
			return errAutomaticSourceMap
		}
		return nil
	})
	if code != 0 {
		_, _ = out.Write(result.Bytes())
		return code
	}
	var report map[string]any
	if json.Unmarshal(result.Bytes(), &report) != nil {
		_, _ = out.Write(result.Bytes())
		return code
	}
	if operation != nil && operation.Direct && report["state"] == "no_eligible_activity" {
		return automaticIdleDeferredSyncReport(out, deferred+len(inventory), "sources_deferred_retryable")
	}
	if report["state"] == "no_eligible_activity" {
		if progress == nil || !automaticFrozenSourceMap(context.Background(), progress, inventory) {
			return partial("source_map_changed")
		}
		again, _, e := automaticSelectedCursors(context.Background(), root, collected, selected, only)
		if e != nil || !reflect.DeepEqual(again, allowed) {
			return partial("source_selection_changed")
		}
		fresh, e := newAutomaticProgress(context.Background(), root, progressScope, allowed, state, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
		if e != nil || fresh == nil {
			return partial("source_selection_changed")
		}
		unchanged := reflect.DeepEqual(fresh.sourceInputs, progress.sourceInputs)
		if !unchanged {
			fresh.close()
			return partial("source_selection_changed")
		}
		sealed, e := clockolitime.LoadTransport(filepath.Dir(t.Directory), filepath.Base(t.Directory))
		if e != nil || !reflect.DeepEqual(sealed, t) {
			fresh.close()
			return partial("time_snapshot_changed")
		}
		empty, e := noEligibleCollectedActivity(context.Background(), fresh.store, c.prepare.DB, inventory, c.prepare.CohortStartUTC, c.prepare.CutoffUTC)
		if e != nil || !empty {
			fresh.close()
			return partial("source_map_changed")
		}
		if len(selected) == 1 && selected["codex"] {
			// An empty cohort proves nothing about historical publications or
			// deleted evidence. Never complete this source through the fallback.
			fresh.close()
			pending := deferred
			if pending >= 0 {
				pending += len(inventory)
			}
			return automaticIdleDeferredSyncReport(out, pending, "sources_deferred_retryable")
		}
		if !automaticClaudeOwnershipCurrent(progress, allowed, inventory, claudeInInventory) {
			fresh.close()
			return partial("source_selection_changed")
		}
		e = fresh.commit(inventory)
		fresh.close()
		if e != nil {
			return partial("matching_progress_unavailable")
		}
		if deferred != 0 {
			return automaticIdleDeferredSyncReport(out, deferred, "sources_deferred_retryable")
		}
		return attributionRunReport(out, "complete", 0, "", 0, 0)
	}
	// A direct-only pass never seals a source as semantically complete.
	if operation != nil && operation.Direct && report["state"] == "complete" {
		report["state"] = "partial"
		report["reason"] = "sources_deferred_retryable"
		report["deferred_sources"] = max(deferred, 0) + len(inventory)
		_ = json.NewEncoder(out).Encode(report)
		return 1
	}
	if report["state"] != "complete" {
		_, _ = out.Write(result.Bytes())
		return code
	}
	if progress != nil {
		again, _, e := automaticSelectedCursors(context.Background(), root, collected, selected, only)
		if e != nil || !reflect.DeepEqual(again, allowed) {
			return partial("source_selection_changed")
		}
		if !automaticFrozenSourceMap(context.Background(), progress, inventory) {
			return partial("source_map_changed")
		}
		fresh, e := newAutomaticProgress(context.Background(), root, progressScope, allowed, state, c.prepare.CutoffUTC, c.prepare.CohortStartUTC)
		if e != nil || fresh == nil {
			return partial("source_selection_changed")
		}
		unchanged := reflect.DeepEqual(fresh.sourceInputs, progress.sourceInputs)
		if !unchanged {
			fresh.close()
			return partial("source_selection_changed")
		}
		// Preparation may have indexed this very source or imported the task
		// catalog. Mark only the post-publication keyed index/revision state;
		// the source inputs themselves must still match the pre-run seal.
		e = fresh.commit(inventory)
		fresh.close()
		if e != nil {
			return partial("matching_progress_unavailable")
		}
	}
	if deferred == 0 {
		_, _ = out.Write(result.Bytes())
		return code
	}
	report["reason"] = "sources_deferred_retryable"
	report["state"] = "partial"
	if deferred >= 0 {
		report["deferred_sources"] = deferred
	} else {
		delete(report, "deferred_sources")
	}
	if json.NewEncoder(out).Encode(report) != nil {
		return 1
	}
	return 1
}

func automaticClaudeOwnershipCurrent(progress *automaticProgress, allowed map[string]bool, inventory map[string]attributionsource.Entry, required bool) bool {
	if !required {
		return true
	}
	if progress == nil {
		return false
	}
	if inventory == nil {
		inventory = map[string]attributionsource.Entry{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	filtered, blocked, err := automaticFilterClaudeNativeOwnership(ctx, progress, allowed, inventory)
	if err != nil || !reflect.DeepEqual(filtered, inventory) {
		return false
	}
	// A known collision between other files must not block a uniquely owned
	// selected Claude file (or Codex). With no selected Claude entry, however,
	// a collision among completed files still forbids a false complete result.
	for _, entry := range inventory {
		if entry.Agent == "claude" {
			return true
		}
	}
	return !blocked
}

func automaticMatchingProgressScope(t clockolitime.TransportSnapshot, c attributionRunFlags, executable, model string) []any {
	// A new calendar day alone is not new activity. Source cursor, keyed index
	// and context revisions are checked separately before reusing completion.
	// The transport head authenticates a particular sealed generation, but
	// is not matching context. Keep repository identity and branch bound;
	// LoadTransport still verifies the exact head before reporting complete.
	repository := t.Repository
	repository.HeadSHA = ""
	parts := []any{automaticMatchingProgressVersion, t.Snapshot, repository, t.Actors, c.prepare.CohortStartUTC, executable, model, activeScope(), portPromptVersion}
	if pinned := t.Snapshot.PinnedTask(); pinned != nil {
		parts = append(parts, pinned)
	}
	return parts
}

func automaticIdleDeferredSyncReport(out io.Writer, deferred int, reason string) int {
	if json.NewEncoder(out).Encode(struct {
		State           string `json:"state"`
		Reason          string `json:"reason"`
		ProviderCases   int    `json:"provider_cases"`
		ProviderCalls   int    `json:"provider_calls"`
		Published       int    `json:"published_decisions"`
		DeferredSources *int   `json:"deferred_sources,omitempty"`
	}{"partial", reason, 0, 0, 0, automaticExactDeferredCount(deferred)}) != nil {
		return 1
	}
	return 1
}

// The cursor filter already counted incomplete Hermes sources. Only sources
// still admitted to matching need to be counted when the live seal is refused.
func deferSelectedHermes(allowed map[string]bool, sources []ai.LocalActivitySource) int {
	if allowed == nil {
		return len(sources)
	}
	deferred := 0
	for key := range allowed {
		if strings.HasPrefix(key, "hermes\x00") {
			delete(allowed, key)
			deferred++
		}
	}
	return deferred
}

func automaticDeferredSyncReport(out io.Writer, deferred int) int {
	if json.NewEncoder(out).Encode(struct {
		attributionReport
		DeferredSources *int `json:"deferred_sources,omitempty"`
	}{attributionSyncReport("partial", "sources_deferred_retryable"), automaticExactDeferredCount(deferred)}) != nil {
		return 1
	}
	return 1
}

// Negative internal counts mean unknown native-session cardinality. Never
// serialize them as exact deferred source totals.
func automaticExactDeferredCount(deferred int) *int {
	if deferred < 0 {
		return nil
	}
	return &deferred
}

// A readable source map is not proof that each source was collected completely.
func automaticSelectedCursors(ctx context.Context, root string, report collectionReport, selected map[string]bool, only ...string) (map[string]bool, int, error) {
	return automaticCollectMatchingInputs(ctx, root, report, selected, nil, only...)
}

type committedMatchingInput struct {
	path, agent string
	id          string
	cursor      activitystore.CursorState
	prefix      *ai.CommittedJSONL
	verify      func(context.Context) error
}

func automaticCollectMatchingInputs(ctx context.Context, root string, report collectionReport, selected map[string]bool, prefixes map[string]committedMatchingInput, only ...string) (map[string]bool, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	allowed := map[string]bool{}
	deferred := 0

	store, err := activitystore.OpenExisting(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		return nil, 0, err
	}
	defer store.Close()
	for _, item := range report.Harnesses {
		if !selected[item.Harness] {
			continue
		}
		var sources []ai.LocalActivitySource
		switch item.Harness {
		case "hermes":
			sources, err = ai.LocalHermesSQLiteSources(ctx)
		case "codex":
			sources, err = ai.LocalCodexSources(ctx)
		case "claude":
			sources, err = ai.LocalClaudeSources(ctx)
		case "opencode":
			sources, err = ai.LocalOpenCodeSQLiteSources(ctx)
			if err == nil {
				var legacy []ai.LocalActivitySource
				legacy, err = ai.LocalOpenCodeFileSources(ctx)
				sources = append(sources, legacy...)
			}
		}
		if err != nil {
			return nil, 0, errors.New("selected discovery changed")
		}
		// A newly appearing source has no committed cursor and is deferred;
		// one vanishing since the collection report is also deferred rather
		// than erasing its earlier decisions or blocking other sources.
		if len(sources) < item.Sources {
			deferred += item.Sources - len(sources)
		}
		seenCodex := map[string]bool{}
		for _, source := range sources {
			if len(only) > 0 && only[0] != "" && source.Harness+"\x00"+source.Path != only[0] {
				continue
			}
			id, e := store.SourceID(source.Harness, source.Type, source.Path)
			if e != nil {
				return nil, 0, e
			}
			cursor, ok, e := store.Cursor(ctx, id)
			if e != nil {
				return nil, 0, e
			}
			if !ok || cursor.Status != "complete" {
				// One source can change after the collector's aggregate report.
				// Do not admit it, but let other exact complete cursors proceed.
				deferred++
				continue
			}
			if source.Harness == "codex" && source.Type == "jsonl" {
				// Alias paths resolve to the same evidence. Only the collector's
				// current physical file is eligible, at most once per pass.
				identity, err := ai.JSONLPhysicalIdentity(source.Path)
				if err != nil || identity != cursor.SourceIdentity || seenCodex[id] {
					continue
				}
				seenCodex[id] = true
			}
			if source.Type == "jsonl" {
				if prefixes != nil {
					info, err := os.Lstat(source.Path)
					if err != nil || !info.Mode().IsRegular() || cursor.Offset <= 0 ||
						cursor.SourceIdentity == "" || cursor.Offset > cursor.SourceSize || info.Size() < cursor.SourceSize {
						deferred++
						continue
					}
					if _, staged, err := store.Stage(ctx, id); err != nil {
						return nil, 0, err
					} else if staged {
						deferred++
						continue
					}
					key := source.Harness + "\x00" + source.Path
					prefixes[key] = committedMatchingInput{id: id, cursor: cursor, prefix: ai.NewCommittedJSONL(source.Path, ai.ClockoliJSONLCursor{
						Offset: cursor.Offset, SourceSize: cursor.SourceSize, PrefixSHA256: cursor.Fingerprint, SourceID: cursor.SourceIdentity,
					})}
					allowed[key] = true
					continue
				}
				info, e := os.Stat(source.Path)
				if e != nil || !info.Mode().IsRegular() || info.Size() != cursor.SourceSize || cursor.Offset != info.Size() {
					if operation != nil && operation.fresh[id] > 0 {
						operation.Growing++
						operation.Missed++
					}
					deferred++
					continue
				}
				verified, e := activitycollect.VerifiedJSONLSource(ctx, store, source, cursor)
				if e != nil {
					return nil, 0, e
				}
				if !verified {
					remainingHashBytes := cursor.SourceSize
					if !automaticVerifiedJSONLHash(ctx, source.Path, cursor.SourceSize, cursor.Fingerprint, &remainingHashBytes) {
						deferred++
						continue
					}
				}
			}
			allowed[source.Harness+"\x00"+source.Path] = true
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	return allowed, deferred, nil
}
