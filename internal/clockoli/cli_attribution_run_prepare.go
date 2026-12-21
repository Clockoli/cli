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
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attribution"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

// AttributionRunPreparation names an independently attested, unfiltered time
// export and the already selected Python-port source inventory. No discovery,
// production repository access or provider invocation occurs here.
type AttributionRunPreparation struct {
	sealed                                                       *clockolitime.AttributionSnapshot
	HermesLive                                                   bool
	DB, Directory, StorageLogin, Destination, ActorKind, ActorID string
	AttestUnfiltered                                             bool
	SourceMap, IdentityKey, AliasKey, HermesState, Graph, Output string
	CohortStartUTC, CutoffUTC, MatchingPolicy                    string
}

type AttributionRunPrepared struct {
	Workspace, DB, Manifest, Port, Wire      string
	Records, Sources, Indexed, ProviderCases int
	Reused                                   bool
}

var errNoEligibleActivity = errors.New("verified empty eligible native activity cohort")

// Check the current collected evidence as well as the native projection.
// A zero-row projection must not hide an eligible collected observation.
func noEligibleCollectedActivity(ctx context.Context, store *activitystore.Store, dbPath string, inventory map[string]attributionsource.Entry, startUTC, cutoffUTC string) (bool, error) {
	start, startErr := time.Parse(time.RFC3339Nano, startUTC)
	end, endErr := time.Parse(time.RFC3339Nano, cutoffUTC)
	if startErr != nil || endErr != nil || !start.Before(end) {
		return false, errors.New("invalid empty cohort bounds")
	}
	rows, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: sqliteURIPath(dbPath), RawQuery: "mode=ro"}).String())
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for _, entry := range inventory {
		if entry.Agent == "hermes" {
			// The selected seal is not the live source identity under which
			// collection persisted observations. Without that binding, an empty
			// lookup could falsely complete an active source.
			return false, errors.New("Hermes live-source identity unavailable for empty completion")
		}
		typ, path := "jsonl", entry.SourcePath
		if entry.Agent == "opencode" {
			typ = "sqlite"
		} else if entry.Agent != "codex" && entry.Agent != "claude" {
			return false, errors.New("unsupported empty completion source")
		}
		sid, err := store.SourceID(entry.Agent, typ, path)
		if err != nil {
			return false, err
		}
		var present int
		err = rows.QueryRowContext(ctx, `SELECT 1 FROM observations WHERE source_id=? AND timestamp_ms>=? AND timestamp_ms<? LIMIT 1`, sid, start.UnixMilli(), end.UnixMilli()).Scan(&present)
		if err == nil {
			return false, nil
		}
		if err != sql.ErrNoRows {
			return false, err
		}
	}
	return true, nil
}

type runPreparationSeal struct {
	Input         string            `json:"input"`
	Artifacts     map[string]string `json:"artifacts"`
	Records       int               `json:"records"`
	Sources       int               `json:"sources"`
	Indexed       int               `json:"indexed"`
	ProviderCases int               `json:"provider_cases"`
}

func runPreparationHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// This is an input revision, not a content hash. Without a dependable change
// counter we cannot cheaply prove that a large file is unchanged.
func runPhysicalInputVersion(path string) (string, error) {
	version, ok := activitycollect.PhysicalFileVersion(path)
	if !ok {
		return "", errors.New("physical input revision unavailable")
	}
	return version, nil
}

// Bind the SQLite main and optional WAL without reading their byte ranges.
func runSQLiteInputVersion(path string) (string, error) {
	main, err := runPhysicalInputVersion(path)
	if err != nil {
		return "", err
	}
	wal := "absent"
	if _, err := os.Lstat(path + "-wal"); err == nil {
		wal, err = runPhysicalInputVersion(path + "-wal")
		if err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	check, err := runPhysicalInputVersion(path)
	if err != nil || check != main {
		return "", errors.New("SQLite input changed during revision check")
	}
	if wal == "absent" {
		if _, err := os.Lstat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("SQLite WAL changed during revision check")
		}
	} else if check, err := runPhysicalInputVersion(path + "-wal"); err != nil || check != wal {
		return "", errors.New("SQLite WAL changed during revision check")
	}
	encoded, err := json.Marshal([]string{"sqlite-physical-input-v1", main, wal})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// Cache reuse verifies every artifact, not only the provider batch.
func runPreparationArtifacts(root string) (map[string]string, error) {
	artifacts := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil || privatefs.Perm(path, info)&0077 != 0 {
			return errors.New("unsafe workspace entry")
		}
		if entry.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return errors.New("nonregular workspace entry")
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "complete.json" {
			return nil
		}
		// The batch result and in-progress marker are written after the
		// preparation seal. The inference command validates them separately;
		// they must not invalidate the immutable prepared request on restart.
		if rel == "port/batch/validated-results.json" || rel == "port/batch/.validated-results.incomplete" {
			return nil
		}
		if len(artifacts) >= 128 {
			return errors.New("workspace artifact limit")
		}
		artifacts[rel], err = runPreparationHash(path)
		return err
	})
	return artifacts, err
}

func (c AttributionRunPreparation) hermesVersion(ctx context.Context, inventory map[string]attributionsource.Entry, sealed bool) (string, error) {
	if c.HermesLive {
		v, e := attributionsource.ReadHermesInputs(ctx, c.HermesState, c.CohortStartUTC, c.CutoffUTC, inventory)
		return v.Digest, e
	}
	if sealed {
		return sealedHermesDigest(c.HermesState)
	}
	return runSQLiteInputVersion(c.HermesState)
}

func (c AttributionRunPreparation) readSnapshot() (clockolitime.AttributionSnapshot, error) {
	snap, err := clockolitime.LoadDirectory(c.Directory, c.StorageLogin, clockolitime.Complete)
	if err != nil || c.sealed == nil {
		return snap, err
	}
	if !slices.Equal(c.sealed.Records, snap.Records) || c.sealed.Completeness != snap.Completeness {
		return clockolitime.AttributionSnapshot{}, errors.New("sealed records changed")
	}
	return *c.sealed, nil
}

func runPreparationInputs(snapshot clockolitime.AttributionSnapshot, c AttributionRunPreparation, inventory map[string]attributionsource.Entry) (string, error) {
	h := sha256.New()
	b, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	h.Write(b)
	if operation != nil {
		for _, entry := range inventory {
			if entry.Agent == "codex" {
				h.Write([]byte("actions-context-v1"))
				break
			}
		}
		if operation.Direct {
			h.Write([]byte("direct-only-v1"))
		}
	}
	if pinned := snapshot.PinnedTask(); pinned != nil {
		raw, err := json.Marshal(pinned)
		if err != nil {
			return "", err
		}
		h.Write(raw)
	}
	// Record.Description is deliberately omitted from public JSON serialization,
	// but it still contributes to the private task context revision.
	for _, r := range snapshot.Records {
		h.Write([]byte{0})
		h.Write([]byte(r.Description))
	}
	// Never use an old preflight to bypass current admission. Stable
	// per-activity receipts are checked independently by incrementalReuse.
	if c.MatchingPolicy == generalLexicalAlgorithmVersion {
		if automaticAlgorithm() == activePolicy {
			h.Write([]byte(activeScope()))
		}
		h.Write([]byte("\x00ordered-instruction-admission-v3"))
	}
	for _, field := range []string{c.DB, c.Directory, c.StorageLogin, c.Destination, c.ActorKind, c.ActorID, c.CohortStartUTC, c.CutoffUTC, c.MatchingPolicy} {
		h.Write([]byte{0})
		h.Write([]byte(field))
	}
	for _, path := range []string{c.SourceMap, c.IdentityKey, c.AliasKey, c.Graph} {
		digest, err := runPreparationHash(path)
		if err != nil {
			return "", err
		}
		h.Write([]byte(digest))
	}
	if c.HermesState != "" {
		digest, err := c.hermesVersion(context.Background(), inventory, false)
		if err != nil {
			return "", err
		}
		h.Write([]byte(digest))
	}
	ids := make([]string, 0, len(inventory))
	for id := range inventory {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	openCodeFingerprints := map[string]string{}
	physicalInputs := map[string]string{}
	for _, id := range ids {
		entry := inventory[id]
		if entry.Agent == "opencode" {
			fingerprint, ok := openCodeFingerprints[entry.SourcePath]
			if !ok {
				snapshot, err := attributionopencode.ReadWindow(context.Background(), entry.SourcePath, c.CohortStartUTC, c.CutoffUTC)
				if err != nil {
					return "", errors.New("OpenCode matching input unavailable")
				}
				fingerprint = snapshot.Fingerprint
				openCodeFingerprints[entry.SourcePath] = fingerprint
			}
			h.Write([]byte(fingerprint))
		}
		if entry.Agent == "codex" || entry.Agent == "claude" {
			digest, err := runPhysicalInputVersion(entry.SourcePath)
			if err != nil {
				return "", err
			}
			physicalInputs[entry.SourcePath] = digest
			h.Write([]byte(digest))
		}
	}
	for path, version := range openCodeFingerprints {
		current, err := attributionopencode.ReadWindow(context.Background(), path, c.CohortStartUTC, c.CutoffUTC)
		if err != nil || current.Fingerprint != version {
			return "", errors.New("OpenCode matching input changed")
		}
	}
	for path, version := range physicalInputs {
		if current, err := runPhysicalInputVersion(path); err != nil || current != version {
			return "", errors.New("selected physical input changed")
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Provider IDs are bounded opaque transport aliases. The canonical task URL
// remains the identity, and this derivation is stable across snapshot revisions.
func runPreparationTaskAlias(url string) string {
	sum := sha256.Sum256([]byte(url))
	return "T" + hex.EncodeToString(sum[:16])
}

func runPreparationManifest(snapshot clockolitime.AttributionSnapshot) ([]byte, error) {
	type interval struct {
		Start string `json:"start"`
		End   string `json:"end"`
	}
	type task struct {
		URL       string     `json:"url"`
		Titles    []string   `json:"titles"`
		Intervals []interval `json:"intervals"`
	}
	tasks := map[string]*task{}
	for _, r := range snapshot.Records {
		// A bare imported identity cannot be silently promoted to a URL task.
		if r.URL == "" || r.TaskID == "" || r.StartUTC.IsZero() || !r.EndUTC.After(r.StartUTC) {
			return nil, errors.New("task manifest requires canonical URL and completed interval")
		}
		key := runPreparationTaskAlias(r.URL)
		t := tasks[key]
		if t == nil {
			t = &task{URL: r.URL}
			tasks[key] = t
		} else if t.URL != r.URL {
			return nil, errors.New("conflicting task URL")
		}
		if r.Title != "" {
			found := false
			for _, title := range t.Titles {
				if title == r.Title {
					found = true
					break
				}
			}
			if !found {
				t.Titles = append(t.Titles, r.Title)
			}
		}
		t.Intervals = append(t.Intervals, interval{r.StartUTC.UTC().Format("2006-01-02T15:04:05.000Z"), r.EndUTC.UTC().Format("2006-01-02T15:04:05.000Z")})
	}
	if pinned := snapshot.PinnedTask(); pinned != nil {
		key := runPreparationTaskAlias(pinned.URL)
		if tasks[key] != nil {
			return nil, errors.New("conflicting pinned task")
		}
		tasks[key] = &task{URL: pinned.URL, Titles: []string{pinned.Title}, Intervals: []interval{}}
	}
	for _, t := range tasks {
		sort.Strings(t.Titles)
		sort.Slice(t.Intervals, func(i, j int) bool {
			if t.Intervals[i].Start == t.Intervals[j].Start {
				return t.Intervals[i].End < t.Intervals[j].End
			}
			return t.Intervals[i].Start < t.Intervals[j].Start
		})
	}
	if len(tasks) == 0 {
		return nil, errors.New("empty task manifest")
	}
	return json.Marshal(struct {
		Tasks map[string]*task `json:"tasks"`
	}{tasks})
}

// Keep revisioned task identities in sync with the validated snapshot. Graph
// changes revise only the affected task; exact case keys guard offered context.
func runPreparationTasks(ctx context.Context, store *activitystore.Store, c AttributionRunPreparation, snapshot clockolitime.AttributionSnapshot) error {
	graphRaw, err := os.ReadFile(c.Graph)
	if err != nil {
		return errors.New("task graph unavailable")
	}
	return runPreparationTasksWithGraph(ctx, store, c, snapshot, graphRaw)
}

// An already verified live graph can be consumed without writing another
// content-addressed copy on every catalog revision.
func runPreparationTasksWithGraph(ctx context.Context, store *activitystore.Store, c AttributionRunPreparation, snapshot clockolitime.AttributionSnapshot, graphRaw []byte) error {
	if len(graphRaw) > 8<<20 {
		return errors.New("task graph unavailable")
	}
	var graph struct {
		Nodes []struct {
			URL       string          `json:"url"`
			Body      string          `json:"body_excerpt"`
			Retrieved json.RawMessage `json:"metadata_retrieved_at_utc"`
		} `json:"nodes"`
		Edges []struct {
			From  string `json:"from"`
			To    string `json:"to"`
			Kind  string `json:"kind"`
			First string `json:"first_known_at"`
		} `json:"edges"`
	}
	if json.Unmarshal(graphRaw, &graph) != nil {
		return errors.New("task graph invalid")
	}
	scope := store.ScopedID("clockoli-time-scope", c.Destination, c.StorageLogin, c.ActorKind, c.ActorID)
	texts := map[string][]string{}
	metadata := map[string][]string{}
	urls := map[string]string{}
	for _, record := range snapshot.CatalogRecords() {
		id := store.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
		urls[id] = record.URL
		// The searchable excerpt is bounded; revision identity must also cover
		// metadata beyond that excerpt without persisting the original text.
		metadata[id] = append(metadata[id], store.ScopedID("port-task-metadata-v4", record.Title, record.Description))
		text := strings.TrimSpace(attribution.SanitizeDirectUser(record.Title+" "+record.Description, 500))
		if text == "" {
			text = "untitled"
		}
		texts[id] = append(texts[id], text)
	}
	ids := make([]string, 0, len(texts))
	for id := range texts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		sort.Strings(texts[id])
		sort.Strings(metadata[id])
		hash := sha256.New()
		distinct := sha256.New()
		for _, list := range [][]string{metadata[id], texts[id]} {
			for i, value := range list {
				if i == 0 || value != list[i-1] {
					io.WriteString(distinct, value)
					io.WriteString(distinct, "\x00")
				}
			}
		}
		for _, value := range metadata[id] {
			io.WriteString(hash, value)
			io.WriteString(hash, "\x00")
		}
		var excerpts []string
		length := 0
		previousText := ""
		for _, value := range texts[id] {
			io.WriteString(hash, value)
			io.WriteString(hash, "\x00")
			if value != previousText && length+len(value)+1 <= 1800 {
				excerpts = append(excerpts, value)
				length += len(value) + 1
			}
			previousText = value
		}
		// Preserve a bounded searchable excerpt and a digest of *all* task
		// distinct metadata, including descriptions beyond the excerpt.
		// The graph is retrospective context, not a global task revision.
		// Only nodes and incident edges of this task revise its metadata;
		// changed offers/relationships remain guarded by exact case keys.
		graphParts := []string{}
		for _, node := range graph.Nodes {
			if node.URL == urls[id] {
				b, _ := json.Marshal(node)
				graphParts = append(graphParts, string(b))
			}
		}
		for _, edge := range graph.Edges {
			if edge.From == urls[id] || edge.To == urls[id] {
				b, _ := json.Marshal(edge)
				graphParts = append(graphParts, string(b))
			}
		}
		sort.Strings(graphParts)
		text := strings.Join(excerpts, " ") + " " + hex.EncodeToString(hash.Sum(nil)) + " " + store.ScopedID("port-task-graph-context-v1", graphParts...)
		previous, _, err := store.AttributionTaskRevision(ctx, id)
		if err != nil {
			return err
		}
		// Adding human time with identical metadata changes no task dependency.
		// Convert the old repeated digest only when it still matches exactly.
		canonical := strings.Join(excerpts, " ") + " " + hex.EncodeToString(distinct.Sum(nil)) + " " + store.ScopedID("port-task-graph-context-v1", graphParts...)
		if previous > 0 && canonical != text {
			if err := store.NormalizeRepeatedTask(ctx, id, previous, text, canonical); err != nil {
				return err
			}
		}
		if _, err := store.UpsertAttributionTask(ctx, activitystore.AttributionTask{ID: id, Text: canonical}, previous); err != nil {
			return err
		}
	}
	return nil
}

// PrepareAttributionRun returns only after every selected source has a complete
// published EOF cursor and Codex has a cursor-verified private index. An
// incomplete collection leaves the create-once workspace for inspection, but
// never writes a reusable seal or calls the port. An unchanged sealed run is
// reused; changed inputs must use a NEW workspace (never overwrite evidence).
func PrepareAttributionRun(ctx context.Context, c AttributionRunPreparation) (AttributionRunPrepared, error) {
	var result AttributionRunPrepared
	fail := func(reason string) (AttributionRunPrepared, error) {
		return result, errors.New("attribution preparation: " + reason)
	}
	if ctx == nil || !c.AttestUnfiltered || !safeImportScopeValue(c.Destination, 2048) || !safeImportScopeValue(c.ActorKind, 96) || !safeImportScopeValue(c.ActorID, 256) || c.StorageLogin == "" {
		return fail("complete scope attestation required")
	}
	for _, path := range []string{c.DB, c.Directory, c.SourceMap, c.IdentityKey, c.AliasKey, c.Graph, c.Output} {
		if !filepath.IsAbs(path) {
			return fail("absolute inputs and output required")
		}
	}
	if c.HermesState != "" && !filepath.IsAbs(c.HermesState) {
		return fail("absolute Hermes state required")
	}
	parent, err := os.Lstat(filepath.Dir(c.Output))
	if err != nil || !parent.IsDir() || privatefs.Perm(filepath.Dir(c.Output), parent)&0077 != 0 {
		return fail("owner-only output parent required")
	}
	snapshot, err := c.readSnapshot()
	if err != nil {
		return fail("invalid complete time snapshot")
	}
	for _, r := range snapshot.CatalogRecords() {
		if r.ActorKind != c.ActorKind || r.ActorID != c.ActorID {
			return fail("actor scope mismatch")
		}
	}
	manifest, err := runPreparationManifest(snapshot)
	if err != nil {
		return fail("invalid task manifest")
	}
	raw, err := os.ReadFile(c.SourceMap)
	if err != nil || len(raw) > 1<<20 {
		return fail("source map unavailable or oversized")
	}
	var inventory map[string]attributionsource.Entry
	if json.Unmarshal(raw, &inventory) != nil || len(inventory) == 0 || len(inventory) > 2048 {
		return fail("invalid selected source map")
	}
	seen := map[string]bool{}
	seenHermes := map[string]bool{}
	seenClaude := map[string]bool{}
	seenOpenCode := map[string]bool{}
	hermes := false
	for id, e := range inventory {
		if id == "" || strings.TrimSpace(id) != id || len(id) > 256 {
			return fail("invalid selected source identity")
		}
		switch e.Agent {
		case "codex":
			if !filepath.IsAbs(e.SourcePath) || seen[e.SourcePath] {
				return fail("invalid selected Codex source")
			}
			seen[e.SourcePath] = true
		case "claude":
			if !filepath.IsAbs(e.SourcePath) || seen[e.SourcePath] || e.NativeSessionID == "" || len(e.NativeSessionID) > 256 || seenClaude[e.NativeSessionID] {
				return fail("invalid selected Claude source or session")
			}
			seen[e.SourcePath] = true
			seenClaude[e.NativeSessionID] = true
		case "opencode":
			if !filepath.IsAbs(e.SourcePath) || e.NativeSessionID == "" || len(e.NativeSessionID) > 256 || seenOpenCode[e.SourcePath+"\x00"+e.NativeSessionID] {
				return fail("invalid selected OpenCode source or session")
			}
			seenOpenCode[e.SourcePath+"\x00"+e.NativeSessionID] = true
		case "hermes":
			if e.NativeSessionID == "" || len(e.NativeSessionID) > 256 || seenHermes[e.NativeSessionID] {
				return fail("invalid selected Hermes session")
			}
			seenHermes[e.NativeSessionID] = true
			hermes = true
		default:
			return fail("unsupported selected source")
		}
	}
	if hermes && c.HermesState == "" {
		return fail("selected Hermes state mismatch")
	}
	initialState := ""
	if c.HermesState != "" {
		initialState, err = c.hermesVersion(ctx, inventory, true)
		if err != nil {
			return fail("sealed Hermes state required")
		}
	}
	input, err := runPreparationInputs(snapshot, c, inventory)
	if err != nil {
		return fail("input unavailable")
	}
	result.Workspace = c.Output
	result.DB = c.DB
	result.Manifest = filepath.Join(c.Output, "manifest.json")
	result.Port = filepath.Join(c.Output, "port")
	result.Wire = filepath.Join(result.Port, "batch", "provider-wire-stdin.txt")
	sealPath := filepath.Join(c.Output, "complete.json")
	if _, err = os.Lstat(c.Output); err == nil {
		info, err := os.Lstat(c.Output)
		if err != nil || !info.IsDir() || privatefs.Perm(c.Output, info)&0077 != 0 {
			return fail("unsafe existing output")
		}
		data, err := os.ReadFile(sealPath)
		if err != nil {
			return fail("existing incomplete output")
		}
		var seal runPreparationSeal
		if json.Unmarshal(data, &seal) != nil || seal.Input != input || len(seal.Artifacts) < 3 {
			return fail("changed inputs or invalid existing output; choose new workspace")
		}
		for _, required := range []string{"manifest.json", "port/activity.sqlite", "port/batch/provider-wire-stdin.txt"} {
			if seal.Artifacts[required] == "" {
				return fail("invalid workspace seal")
			}
		}
		artifacts, e := runPreparationArtifacts(c.Output)
		if e != nil || len(artifacts) != len(seal.Artifacts) {
			return fail("workspace artifact changed")
		}
		for path, expected := range seal.Artifacts {
			if artifacts[path] != expected {
				return fail("workspace artifact changed")
			}
		}
		if hermes && !c.HermesLive {
			// The immutable port artifacts can be reused, but native mapping
			// still requires this selected seal's published complete cursor.
			// A previous reconciliation may have marked it missing.
			store, e := activitystore.OpenExistingWritable(ctx, attributionOptions(result.DB))
			if e != nil {
				return fail("storage unavailable")
			}
			source := ai.LocalActivitySource{Harness: "hermes", Type: "sqlite", Path: c.HermesState}
			outcome, e := activitycollect.CollectHermes(ctx, store, source)
			if e == nil && outcome.Status == "complete" {
				var sid string
				sid, e = store.SourceID("hermes", "sqlite", c.HermesState)
				if e == nil {
					var cursor activitystore.CursorState
					var exists bool
					cursor, exists, e = store.Cursor(ctx, sid)
					if e == nil && (!exists || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize) {
						e = errors.New("incomplete selected Hermes cursor")
					}
				}
			}
			if closeErr := store.Close(); e == nil {
				e = closeErr
			}
			if current, digestErr := sealedHermesDigest(c.HermesState); e != nil || outcome.Status != "complete" || digestErr != nil || current != initialState {
				return fail("selected Hermes collection incomplete")
			}
		}
		result.Records = seal.Records
		result.Sources = seal.Sources
		result.Indexed = seal.Indexed
		result.ProviderCases = seal.ProviderCases
		result.Reused = true
		return result, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail("output unavailable")
	}
	if err = privatefs.Mkdir(c.Output, 0700); err != nil {
		return fail("create-once output unavailable")
	}
	if filepath.Clean(c.DB) == filepath.Clean(filepath.Join(c.Output, "activitystore.sqlite")) || strings.HasPrefix(filepath.Clean(c.DB), filepath.Clean(c.Output)+string(filepath.Separator)) {
		return fail("store must be outside create-once workspace")
	}
	store, err := activitystore.Open(ctx, attributionOptions(result.DB))
	if err != nil {
		return fail("storage unavailable")
	}
	scope := activitystore.TimeImportScope{Destination: c.Destination, StorageLogin: c.StorageLogin, ActorKind: c.ActorKind, ActorID: c.ActorID, CompleteIndexValidated: true}
	if err = store.ImportClockoliSnapshot(ctx, scope, snapshot); err != nil {
		store.Close()
		return fail("time import failed")
	}
	if err = runPreparationTasks(ctx, store, c, snapshot); err != nil {
		store.Close()
		return fail("task index failed")
	}
	history := priorTaskContext(ctx, store, c, snapshot, inventory)
	ids := make([]string, 0, len(inventory))
	for id := range inventory {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	codexPaths := []string{}
	for _, id := range ids {
		entry := inventory[id]
		if entry.Agent != "codex" && entry.Agent != "claude" {
			continue
		}
		source := ai.LocalActivitySource{Harness: entry.Agent, Type: "jsonl", Path: entry.SourcePath}
		sid, e := store.SourceID(source.Harness, source.Type, source.Path)
		if e != nil {
			store.Close()
			return fail("source identity failed")
		}
		complete := false
		for page := 0; page < 64; page++ {
			before, e := reconciliationCollectionOffset(ctx, store, sid)
			if e != nil {
				break
			}
			outcome, e := activitycollect.Collect(ctx, store, source)
			if e == nil && outcome.Status == "complete" {
				complete = true
				break
			}
			if outcome.Status != "partial" || !errors.Is(e, ai.ErrClockoliJSONLBudget) {
				break
			}
			after, e := reconciliationCollectionOffset(ctx, store, sid)
			if e != nil || after <= before {
				break
			}
		}
		cursor, exists, e := store.Cursor(ctx, sid)
		if !complete || e != nil || !exists || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize {
			store.Close()
			return fail("selected JSONL collection incomplete")
		}
		if entry.Agent == "codex" {
			codexPaths = append(codexPaths, entry.SourcePath)
		}
	}
	if hermes && !c.HermesLive {
		source := ai.LocalActivitySource{Harness: "hermes", Type: "sqlite", Path: c.HermesState}
		outcome, e := activitycollect.CollectHermes(ctx, store, source)
		if e != nil || outcome.Status != "complete" {
			store.Close()
			return fail("selected Hermes collection incomplete")
		}
		sid, e := store.SourceID("hermes", "sqlite", c.HermesState)
		if e != nil {
			store.Close()
			return fail("Hermes identity failed")
		}
		cursor, exists, e := store.Cursor(ctx, sid)
		if e != nil || !exists || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize {
			store.Close()
			return fail("Hermes cursor incomplete")
		}
	}
	if err = store.Close(); err != nil {
		return fail("storage close failed")
	}
	for _, path := range codexPaths {
		var out, diag bytes.Buffer
		if runAttributionIndex([]string{"--db", result.DB, "--harness", "codex", "--source", path}, &out, &diag) != 0 {
			return fail("Codex index incomplete")
		}
		var indexed attributionReport
		if json.Unmarshal(out.Bytes(), &indexed) != nil || indexed.State != "complete" {
			return fail("Codex index incomplete")
		}
		result.Indexed += indexed.Indexed
	}
	if err = os.WriteFile(result.Manifest, manifest, 0600); err != nil {
		return fail("manifest write failed")
	}
	var output, diagnostic bytes.Buffer
	if runAttributionPortPrepareScoped([]string{"--source-map", c.SourceMap, "--identity-key", c.IdentityKey, "--alias-key", c.AliasKey, "--hermes-state", c.HermesState, "--manifest", result.Manifest, "--graph", c.Graph, "--output", result.Port, "--matching-policy", c.MatchingPolicy, "--cohort-start-utc", c.CohortStartUTC, "--cutoff-utc", c.CutoffUTC}, &output, &diagnostic, true, history) != 0 {
		return fail("port preparation incomplete")
	}
	var summary struct {
		State string `json:"state"`
		Cases int    `json:"provider_cases"`
		Calls int    `json:"provider_calls"`
	}
	if json.Unmarshal(output.Bytes(), &summary) != nil || (summary.State != "complete" && summary.State != "no_eligible_activity") || summary.Calls != 0 || (summary.State == "no_eligible_activity" && summary.Cases != 0) {
		return fail("port result invalid")
	}
	// The port's inventory lookup can omit an explicitly named native session
	// that is absent from the sealed state. Such a batch is not complete for
	// this caller's selected source set, even if the port itself finished.
	index, err := sql.Open("sqlite", filepath.Join(result.Port, "index.sqlite"))
	if err != nil {
		return fail("source index unavailable")
	}
	for _, id := range ids {
		var count int
		e := index.QueryRowContext(ctx, `SELECT count(*) FROM sources WHERE source_id=?`, id).Scan(&count)
		if e != nil || count != 1 {
			index.Close()
			return fail("selected source absent from port index")
		}
	}
	if err = index.Close(); err != nil {
		return fail("source index close failed")
	}
	result.Records = len(snapshot.Records)
	result.Sources = len(inventory)
	result.ProviderCases = summary.Cases
	current, err := runPreparationInputs(snapshot, c, inventory)
	if err != nil || current != input {
		return fail("source inputs changed during preparation")
	}
	if c.HermesState != "" {
		if currentState, err := c.hermesVersion(ctx, inventory, true); err != nil || currentState != initialState {
			return fail("Hermes state changed during preparation")
		}
	}
	again, err := c.readSnapshot()
	if err != nil {
		return fail("time snapshot changed during preparation")
	}
	againInput, err := runPreparationInputs(again, c, inventory)
	if err != nil || againInput != input {
		return fail("time snapshot changed during preparation")
	}
	if summary.State == "no_eligible_activity" {
		// The native index alone is insufficient: a broken projection could
		// suppress activity that the complete collector already retained.
		collected, e := activitystore.OpenExisting(ctx, attributionOptions(c.DB))
		if e != nil {
			return fail("collected evidence unavailable")
		}
		empty, e := noEligibleCollectedActivity(ctx, collected, c.DB, inventory, c.CohortStartUTC, c.CutoffUTC)
		closeErr := collected.Close()
		if e != nil || closeErr != nil || !empty {
			return fail("collected eligible activity not empty")
		}
		return result, errNoEligibleActivity
	}
	artifacts, err := runPreparationArtifacts(c.Output)
	if err != nil {
		return fail("artifact unavailable or unsafe")
	}
	seal := runPreparationSeal{Input: input, Artifacts: artifacts, Records: result.Records, Sources: result.Sources, Indexed: result.Indexed, ProviderCases: result.ProviderCases}
	data, err := json.Marshal(seal)
	if err != nil {
		return fail("seal failed")
	}
	f, err := os.OpenFile(sealPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fail("seal create failed")
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return fail("seal write failed")
	}
	return result, nil
}
