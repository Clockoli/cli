package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

type collectionHarness struct {
	CommittedBytes int64  `json:"committed_bytes,omitempty"`
	AdvancedBytes  int64  `json:"advanced_bytes,omitempty"`
	UnreadBytes    int64  `json:"unread_bytes,omitempty"`
	Harness        string `json:"harness"`
	State          string `json:"state"`
	ErrorCode      string `json:"error_code,omitempty"`
	Sources        int    `json:"sources"`
	Missing        int    `json:"missing"`
	Observations   int    `json:"observations"`
	UsageEvents    int    `json:"usage_events"`
}

// State describes this invocation's selected harnesses; Summary describes all
// persisted sources, including harnesses that were not selected this run.
type collectionReport struct {
	Generic   *collectionHarness     `json:"generic,omitempty"`
	State     string                 `json:"state"`
	Harnesses []collectionHarness    `json:"harnesses"`
	Summary   *activitystore.Summary `json:"summary,omitempty"`
}

// Collection is separate from the ephemeral scan command. Unsupported formats
// remain explicit instead of silently reporting a complete all-agent result.
func runPersistentCollect(args []string, stdout, stderr io.Writer) int {
	var configured *genericPass
	return collectPass(args, stdout, stderr, &configured, nil)
}

// collectionActivity is display-only. Index counts previously checked
// paths in the current harness inventory; no current file path is stored.
type collectionActivity struct {
	Harness      string `json:"harness"`
	Index        int    `json:"index"`
	Total        int    `json:"total"`
	CheckedBytes int64  `json:"checked_bytes,omitempty"`
}

// A nil output suppresses extra discovery for restricted sync commands.
func collectPass(args []string, stdout, stderr io.Writer, configured **genericPass, progress func(collectionActivity)) int {
	flags := flag.NewFlagSet("collect", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "local activity database")
	harness := flags.String("harness", "all", "agent harness")
	activityStart := flags.String("activity-start-utc", "", "private normal-sync activity lower bound")
	activityEnd := flags.String("activity-end-utc", "", "private normal-sync activity upper bound")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Invalid collection arguments")
		return 2
	}
	var startUTC, endUTC time.Time
	if *activityStart != "" || *activityEnd != "" {
		var startErr, endErr error
		startUTC, startErr = time.Parse(time.RFC3339Nano, *activityStart)
		endUTC, endErr = time.Parse(time.RFC3339Nano, *activityEnd)
		if startErr != nil || endErr != nil || startUTC.Location() != time.UTC || endUTC.Location() != time.UTC || !startUTC.Before(endUTC) {
			fmt.Fprintln(stderr, "Invalid UTC activity window")
			return 2
		}
	}
	names := []string{"codex", "claude", "hermes", "opencode"}
	if *harness != "all" {
		switch *harness {
		case "codex", "claude", "hermes", "opencode":
			names = []string{*harness}
		default:
			fmt.Fprintln(stderr, "Unknown harness")
			return 2
		}
	}
	ctx := context.Background()
	report := collectionReport{State: "unavailable", Harnesses: make([]collectionHarness, 0, len(names))}
	found := make(map[string][]ai.LocalActivitySource)
	for _, name := range names {
		item := collectionHarness{Harness: name, State: "unavailable"}
		var discoveryErr error
		switch name {
		case "codex":
			found[name], discoveryErr = ai.LocalCodexSources(ctx)
		case "claude":
			found[name], discoveryErr = ai.LocalClaudeSources(ctx)
		case "hermes":
			found[name], discoveryErr = ai.LocalHermesSQLiteSources(ctx)
		case "opencode":
			found[name], discoveryErr = ai.LocalOpenCodeSQLiteSources(ctx)
			if discoveryErr == nil {
				var legacy []ai.LocalActivitySource
				legacy, discoveryErr = ai.LocalOpenCodeFileSources(ctx)
				if discoveryErr == nil {
					found[name] = append(found[name], legacy...)
				}
			}
		default:
			item.ErrorCode = "not_implemented"
		}
		if discoveryErr != nil {
			item.State, item.ErrorCode = "partial", "discovery"
			found[name] = nil
		}
		report.Harnesses = append(report.Harnesses, item)
	}
	var sourceCount int
	for _, sources := range found {
		sourceCount += len(sources)
	}
	opts := activitystore.Options{DBPath: *path}
	if *path != "" {
		opts.ConfigDir = filepath.Dir(*path)
	}
	if configured != nil && *path == "" && *harness == "all" {
		consent, e := attributionConsentPath()
		if e == nil {
			*configured, e = collectConfigured(ctx, filepath.Dir(consent))
		}
		if e != nil {
			report.Generic = &collectionHarness{Harness: "generic", State: "partial", ErrorCode: "unavailable"}
		} else if g := *configured; g != nil {
			report.Generic = &collectionHarness{Harness: "generic", State: "complete", Sources: g.stats.Sources, Observations: g.stats.Observations, UsageEvents: g.stats.Usage}
		}
	}
	if sourceCount == 0 {
		store, openErr := activitystore.OpenExistingWritable(ctx, opts)
		if openErr != nil && !errors.Is(openErr, activitystore.ErrUninitialized) {
			fmt.Fprintln(stderr, "Unable to read local activity storage")
			return 1
		}
		if openErr == nil {
			defer store.Close() //nolint:errcheck
			for i := range report.Harnesses {
				item := &report.Harnesses[i]
				if item.State == "partial" || item.ErrorCode == "not_implemented" {
					continue // discovery failed or this format has no collector
				}
				reconciled, err := reconcileCollectedSources(ctx, store, item.Harness, nil, *path)
				if err != nil {
					item.State, item.ErrorCode = "partial", "io"
					continue
				}
				item.Missing = reconciled.Missing
			}
			summary, err := store.Summary(ctx)
			if err != nil {
				fmt.Fprintln(stderr, "Unable to read activity summary")
				return 1
			}
			report.Summary = &summary
		}
		for _, item := range report.Harnesses {
			if item.State == "partial" {
				report.State = "partial"
				break
			}
		}
		return writeCollectionReport(report, stdout, stderr)
	}
	store, err := activitystore.Open(ctx, opts)
	if err != nil {
		fmt.Fprintln(stderr, "Unable to initialize local activity storage")
		return 1
	}
	defer store.Close() //nolint:errcheck
	// Bare collection uses the same persisted cohort as automatic matching.
	// Explicit independent stores retain their existing import semantics.
	if *path == "" && startUTC.IsZero() && (len(found["hermes"]) != 0 || len(found["opencode"]) != 0) {
		consent, e := attributionConsentPath()
		if e != nil {
			return 1
		}
		window, e := automaticActivityWindow(filepath.Dir(consent), time.Now(), "", "")
		if e != nil {
			return 1
		}
		startUTC, endUTC = window.Start, window.End
	}
	for i := range report.Harnesses {
		item := &report.Harnesses[i]
		sources := found[item.Harness]
		if len(sources) == 0 {
			if item.State != "partial" && item.ErrorCode != "not_implemented" {
				reconciled, reconcileErr := reconcileCollectedSources(ctx, store, item.Harness, nil, *path)
				if reconcileErr != nil {
					item.State, item.ErrorCode = "partial", "io"
				} else {
					item.Missing = reconciled.Missing
				}
			}
			continue
		}
		if item.Harness == "opencode" {
			var sqlite, legacy bool
			for _, source := range sources {
				sqlite = sqlite || source.Type == "sqlite"
				legacy = legacy || source.Type == "json"
			}
			if sqlite && legacy {
				// The same native message may exist in both formats. Until
				// ownership is reconciled, do not publish duplicate usage or
				// infer disappearance from either inventory.
				item.State, item.ErrorCode, item.Sources = "partial", "mixed_formats", len(sources)
				continue
			}
		}
		item.State = "complete"
		item.Sources = len(sources)
		collectedCodex := map[string]bool{}
		if item.Harness == "codex" {
			ranks := map[string]int{}
			for _, source := range sources {
				ranks[source.Path] = activitycollect.RankCodexSource(ctx, store, source)
			}
			sort.SliceStable(sources, func(i, j int) bool { return ranks[sources[i].Path] < ranks[sources[j].Path] })
		}
		for index, source := range sources {
			var codexID string
			if item.Harness == "codex" {
				id, err := activitycollect.ResolveCodexSource(ctx, store, source)
				if err != nil {
					item.State, item.ErrorCode = "partial", "source_unverified"
					continue
				}
				if collectedCodex[id] {
					continue
				}
				codexID = id
			}
			if progress != nil {
				progress(collectionActivity{Harness: item.Harness, Index: index, Total: len(sources), CheckedBytes: item.CommittedBytes})
			}
			var out activitycollect.Outcome
			var readErr error
			switch item.Harness {
			case "opencode":
				if source.Type == "json" {
					if startUTC.IsZero() {
						out, readErr = activitycollect.CollectOpenCodeFile(ctx, store, source)
					} else {
						out, readErr = activitycollect.CollectOpenCodeFileDateRange(ctx, store, source, startUTC, endUTC)
					}
				} else {
					if startUTC.IsZero() {
						out, readErr = activitycollect.CollectOpenCode(ctx, store, source)
					} else {
						out, readErr = activitycollect.CollectOpenCodeDateRange(ctx, store, source, startUTC, endUTC)
					}
				}
			case "hermes":
				if startUTC.IsZero() {
					out, readErr = activitycollect.CollectHermes(ctx, store, source)
				} else {
					out, readErr = activitycollect.CollectHermesDateRange(ctx, store, source, startUTC, endUTC)
				}
			default:
				if startUTC.IsZero() {
					out, readErr = activitycollect.Collect(ctx, store, source)
				} else {
					out, readErr = activitycollect.CollectDateRange(ctx, store, source, startUTC, endUTC)
				}
			}
			if codexID != "" {
				// An unverified original path must not prevent a proven copy
				// later in the same inventory from supplying the source.
				cursor, found, err := store.Cursor(ctx, codexID)
				if err == nil && found && cursor.Status == "complete" {
					collectedCodex[codexID] = true
				}
			}
			item.AdvancedBytes += out.AdvancedBytes
			item.CommittedBytes += out.CommittedBytes
			item.UnreadBytes += out.UnreadBytes
			item.Observations += out.Observations
			item.UsageEvents += out.UsageEvents
			if readErr != nil || out.Status != "complete" {
				item.State = "partial"
				if out.ErrorCode != "" {
					item.ErrorCode = out.ErrorCode
				} else {
					item.ErrorCode = "unknown"
				}
			}
		}
		reconciled, reconcileErr := reconcileCollectedSources(ctx, store, item.Harness, sources, *path)
		if reconcileErr != nil {
			item.State, item.ErrorCode = "partial", "io"
		} else {
			item.Missing = reconciled.Missing
		}
	}
	summary, err := store.Summary(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "Unable to read activity summary")
		return 1
	}
	report.Summary = &summary
	report.State = "complete"
	for _, item := range report.Harnesses {
		if item.State == "partial" || (item.State == "unavailable" && item.ErrorCode == "not_implemented") {
			report.State = "partial"
			break
		}
		if item.State == "unavailable" && report.State == "complete" {
			report.State = "unavailable"
		}
	}
	return writeCollectionReport(report, stdout, stderr)
}

// Generated seals are not live Hermes discovery results. Preserve only those
// already present in this store and still verified in the owner-private root;
// absent seals and genuinely absent live sources retain normal missing semantics.
func reconcileCollectedSources(ctx context.Context, store *activitystore.Store, harness string, discovered []ai.LocalActivitySource, dbPath string) (activitycollect.ReconcileOutcome, error) {
	if harness != "hermes" || dbPath != "" {
		return activitycollect.ReconcileMissing(ctx, store, harness, discovered)
	}
	consent, err := attributionConsentPath()
	if err != nil {
		return activitycollect.ReconcileOutcome{}, err
	}
	root := filepath.Dir(consent)
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return activitycollect.ReconcileMissing(ctx, store, harness, discovered)
	}
	if err != nil || !info.IsDir() || privatefs.Perm(root, info) != 0700 {
		return activitycollect.ReconcileOutcome{}, errors.New("unsafe private seal directory")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) > 8192 {
		return activitycollect.ReconcileOutcome{}, errors.New("private seal inventory unavailable")
	}
	stored, err := store.StoredSources(ctx, "hermes")
	if err != nil {
		return activitycollect.ReconcileOutcome{}, err
	}
	known := make(map[string]bool, len(stored))
	for _, source := range stored {
		known[source.ID] = true
	}
	for _, entry := range entries {
		name := entry.Name()
		if len(name) != len("hermes-")+64+len(".sqlite") || !strings.HasPrefix(name, "hermes-") || !strings.HasSuffix(name, ".sqlite") {
			continue
		}
		digest := strings.TrimSuffix(strings.TrimPrefix(name, "hermes-"), ".sqlite")
		if strings.Trim(digest, "0123456789abcdef") != "" {
			continue
		}
		path := filepath.Join(root, name)
		id, err := store.SourceID("hermes", "sqlite", path)
		if err != nil {
			return activitycollect.ReconcileOutcome{}, err
		}
		if !known[id] {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() <= 0 || info.Size() > automaticHermesMaxBytes {
			return activitycollect.ReconcileOutcome{}, errors.New("unsafe stored Hermes seal")
		}
		actual, err := sealedHermesDigest(path)
		if err != nil || actual != digest {
			return activitycollect.ReconcileOutcome{}, errors.New("stored Hermes seal changed")
		}
		discovered = append(discovered, ai.LocalActivitySource{Harness: "hermes", Type: "sqlite", Path: path})
	}
	return activitycollect.ReconcileMissing(ctx, store, harness, discovered)
}

func writeCollectionReport(report collectionReport, stdout, stderr io.Writer) int {
	if report.Generic != nil {
		if report.Generic.State == "partial" {
			report.State = "partial"
		} else if report.State == "unavailable" && report.Generic.Sources > 0 {
			report.State = "partial"
		}
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "Unable to write collection report")
		return 1
	}
	return 0
}
