package clockoli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockoligit"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

const gitShadowUsage = "Usage: clockoli attribution background git-shadow status|enable|disable|refresh [--sealed-bridge ABSOLUTE_GENERATION_DIR]"

func runGitShadow(args []string, out, diag io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(out, gitShadowUsage)
		return 0
	}
	if args[0] == "refresh" {
		flags := flag.NewFlagSet("git-shadow refresh", flag.ContinueOnError)
		flags.SetOutput(diag)
		sealed := flags.String("sealed-bridge", "", "diagnostic comparison with an existing sealed bridge generation")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *sealed != "" && !filepath.IsAbs(*sealed) {
			return 2
		}
		path, err := attributionConsentPath()
		if err != nil {
			return 1
		}
		status := clockoligit.RefreshShadow(context.Background(), time.Now(), true, compareGitShadow(filepath.Dir(path), *sealed))
		if err := json.NewEncoder(out).Encode(status); err != nil || status.State != "ready" {
			return 1
		}
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(diag, gitShadowUsage)
		return 2
	}
	switch args[0] {
	case "enable", "disable":
		if err := clockoligit.SetShadow(args[0] == "enable"); err != nil {
			fmt.Fprintln(diag, "Unable to update Git shadow setting; verify the local connection and retry when it is idle.")
			return 1
		}
	case "status":
	default:
		fmt.Fprintln(diag, gitShadowUsage)
		return 2
	}
	if err := json.NewEncoder(out).Encode(clockoligit.ShadowHealth(time.Now())); err != nil {
		return 1
	}
	return 0
}

// compareGitShadow reads the existing sealed bridge and activity database.
// It never issues a browser request, updates records, or prepares an inference
// payload with real native instruction text.
func compareGitShadow(root, sealed string) clockoligit.CompareShadow {
	var b clockolitime.TransportSnapshot
	var checked, available bool
	var generation, base string
	var observed time.Time
	return func(ctx context.Context, s clockoligit.ShadowSnapshot, asOf time.Time, prior *clockoligit.Comparison) *clockoligit.Comparison {
		if !checked {
			checked = true
			if sealed != "" {
				base, generation = filepath.Dir(sealed), filepath.Base(sealed)
				b, _ = clockolitime.LoadTransport(base, generation)
				available, observed = b.Directory != "", b.ObservedAt
			} else if bridge, _, err := clockolitime.BridgeDirectory(); err == nil {
				if nonce, stamp, err := clockolitime.LatestLocalTransportMarker(bridge); err == nil {
					base, generation, observed, available = bridge, nonce, stamp, true
				}
			}
		}
		if s.Branch == "" {
			if prior != nil && prior.Version == clockoligit.ComparisonVersion && prior.GitHead == s.Head && prior.BridgeGeneration == generation &&
				prior.BridgeObserved.Equal(observed) && prior.State != "cached_snapshot_unavailable" &&
				(prior.Candidates == nil || prior.Candidates.State != "activity_database_unavailable") &&
				(available || prior.State == "bridge_unavailable") {
				if sealed == "" && available && asOf.Sub(observed) > 30*time.Minute {
					reused := *prior
					reused.BridgeFreshness = "stale"
					return &reused
				}
				return prior
			}
			return &clockoligit.Comparison{State: "needs_snapshot"}
		}
		if available && b.Directory == "" {
			b, _ = clockolitime.LoadTransport(base, generation)
			available = b.Directory != ""
		}
		end := asOf.UTC()
		if available && b.ObservedAt.Before(end) {
			end = b.ObservedAt.UTC()
		}
		from := end.Add(-30 * 24 * time.Hour)
		if !available {
			totals := clockoligit.GitWindow(s, from, end)
			report := &clockoligit.Comparison{Version: clockoligit.ComparisonVersion, State: "bridge_unavailable", GitHead: s.Head,
				WindowStart: from, WindowEnd: end, Git: &totals, GitTimer: s.Active != nil}
			if sealed != "" || generation != "" {
				report.State = "sealed_bridge_unavailable"
			}
			return report
		}
		report := clockoligit.Compare(s, b, from, end)
		report.BridgeGeneration = generation
		report.BridgeFreshness = "fresh"
		if sealed != "" {
			report.BridgeFreshness = "historical_replay"
		} else if asOf.Sub(b.ObservedAt) > 30*time.Minute {
			report.BridgeFreshness = "stale"
		}
		if report.Git != nil && report.Bridge != nil {
			report.Candidates = compareShadowCandidates(ctx, root, b, s, end)
		}
		return &report
	}
}

func compareShadowCandidates(ctx context.Context, root string, bridge clockolitime.TransportSnapshot, git clockoligit.ShadowSnapshot, end time.Time) *clockoligit.CandidateComparison {
	start := end.Add(-7 * 24 * time.Hour)
	result := &clockoligit.CandidateComparison{State: "activity_database_unavailable", WindowStart: start, AsOf: end}
	store, err := activitystore.OpenExisting(ctx, activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		return result
	}
	defer store.Close()
	if len(bridge.Actors) != 1 {
		result.State = "ambiguous_bridge_actor"
		return result
	}
	actor := bridge.Actors[0]
	destination := "github:" + strconv.FormatInt(bridge.Repository.ID, 10) + ":" + bridge.Repository.Branch
	scope := store.ScopedID("clockoli-time-scope", destination, bridge.Repository.StorageLogin, actor.Kind, actor.ID)
	keys := func(snapshot clockolitime.AttributionSnapshot) ([]string, []d.Record, error) {
		for _, r := range snapshot.Records {
			if r.ActorKind != actor.Kind || r.ActorID != actor.ID {
				return nil, nil, fmt.Errorf("actor mismatch")
			}
		}
		records, _, err := strategyIncrementalCatalog(store, scope, snapshot)
		if err != nil {
			return nil, nil, err
		}
		plan, err := d.PrepareIncremental(nil, records, nil, start.UnixMilli(), end.UnixMilli(), 0)
		return plan.Keys, records, err
	}
	bridgeKeys, bridgeRecords, e1 := keys(bridge.Snapshot)
	gitKeys, gitRecords, e2 := keys(clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: git.Records})
	if e1 != nil || e2 != nil {
		result.State = "invalid_attribution_catalog"
		return result
	}
	result.BridgeOnlyReasons = map[string]int{}
	result.GitOnlyReasons = map[string]int{}
	for _, key := range bridgeKeys {
		if slices.Contains(gitKeys, key) {
			result.Both++
		} else {
			result.BridgeOnly++
			result.BridgeOnlyReasons[missingShadowCandidate(key, gitRecords, start.UnixMilli(), end.UnixMilli())]++
		}
	}
	for _, key := range gitKeys {
		if !slices.Contains(bridgeKeys, key) {
			result.GitOnly++
			result.GitOnlyReasons[missingShadowCandidate(key, bridgeRecords, start.UnixMilli(), end.UnixMilli())]++
		}
	}
	result.State = "compared_shared_strategy_d_catalog"
	// This is a collection-coverage count. The strategy shares one catalog
	// across the batch, while native request eligibility depends on projection.
	count, cap, err := shadowObservations(ctx, store, start, end)
	if err == nil {
		result.ObservedUserRows, result.ObservationCapped = &count, cap
	}
	return result
}

func shadowObservations(ctx context.Context, store *activitystore.Store, start, end time.Time) (int, bool, error) {
	stamp, id, total := start.UnixMilli()-1, "", 0
	const page = 100
	for i := 0; i < 80; i++ {
		rows, err := store.ListReconciliationObservations(ctx, stamp, id, page)
		if err != nil {
			return 0, false, err
		}
		for _, row := range rows {
			if row.TimestampMS >= end.UnixMilli() {
				return total, false, nil
			}
			if row.Role == "user" {
				total++
			}
			stamp, id = row.TimestampMS, row.ID
		}
		if len(rows) < page {
			return total, false, nil
		}
	}
	return total, true, nil
}

func missingShadowCandidate(key string, records []d.Record, start, end int64) string {
	present := false
	for _, r := range records {
		if r.Key != key {
			continue
		}
		present = true
		if r.Start < end && r.End > start && r.Known > end {
			return "record_version_known_after_cutoff"
		}
	}
	if present {
		return "no_completed_interval_in_window"
	}
	return "task_absent_from_snapshot"
}
