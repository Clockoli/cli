package clockoli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"strconv"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// The opt-in is local to this installation. No history discovery or storage
// initialization happens until the user has consented once.
func attributionConsentPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "clockoli", "activity", "history-inference-consent-v2.json"), nil
}

func attributionHistoryConsent(path string, grant bool) (bool, error) {

	parent := filepath.Dir(path)
	for _, directory := range []string{filepath.Dir(parent), parent} {
		if dir, err := os.Lstat(directory); err == nil {
			if !dir.IsDir() || privatefs.Perm(directory, dir) != 0700 {
				return false, errors.New("unsafe history consent directory")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 {
			return false, errors.New("unsafe history consent")
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) > 256 || string(data) != "{\"version\":2,\"histories\":[\"codex\",\"claude\",\"hermes\",\"opencode\"],\"inference_provider\":\"codex\"}\n" {
			return false, errors.New("invalid history consent")
		}
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) && !grant {
		return false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := privatefs.MkdirAll(parent, 0700); err != nil {
		return false, err
	}
	for _, directory := range []string{filepath.Dir(parent), parent} {
		dir, err := os.Lstat(directory)
		if err != nil || !dir.IsDir() || privatefs.Perm(directory, dir) != 0700 {
			return false, errors.New("unsafe history consent directory")
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return attributionHistoryConsent(path, false)
	}
	if err != nil {
		return false, err
	}
	if _, err = file.WriteString("{\"version\":2,\"histories\":[\"codex\",\"claude\",\"hermes\",\"opencode\"],\"inference_provider\":\"codex\"}\n"); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return false, err
	}
	return true, nil
}

func attributionPrivateKey(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		var key [32]byte
		if _, err = io.ReadFull(rand.Reader, key[:]); err != nil {
			return errors.New("private key generation failed")
		}
		var file *os.File
		file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			_, err = file.Write(key[:])
			if err == nil {
				err = file.Sync()
			}
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				os.Remove(path)
				return err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() != 32 {
		return errors.New("unsafe private key")
	}
	return nil
}

func attributionPrivateDefaults(consentPath string) error {
	root := filepath.Dir(consentPath)
	store, err := activitystore.Open(context.Background(), activitystore.Options{})
	if err != nil {
		return err
	}
	if err := store.Close(); err != nil {
		return err
	}
	if err := attributionPrivateKey(filepath.Join(root, "alias.key")); err != nil {
		return err
	}
	cache := filepath.Join(root, "cache")
	if err := privatefs.Mkdir(cache, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(cache)
	if err != nil || !info.IsDir() || privatefs.Perm(cache, info) != 0700 {
		return errors.New("unsafe private cache")
	}
	return nil
}

// The extension polls the folder on an alarm, then reads the complete personal
// time snapshot. Three seconds is not enough for either operation in a live run.
var attributionBridgeWait = 3 * time.Minute

var codexUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validCodexSession(id string) bool { return codexUUID.MatchString(id) }
func runAttributionSync(args []string, out, diag io.Writer) int {
	return runSyncPass(args, out, diag, nil)
}
func runSyncPass(args []string, out, diag io.Writer, d *dailyRun) (result int) {
	flags := flag.NewFlagSet("attribution sync", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	consent := flags.Bool("consent-history", false, "allow collection of Codex, Claude, Hermes and OpenCode history and inference with the authenticated Codex CLI")
	hermesOnly := flags.Bool("hermes-only", false, "restrict this matching pass to collected Hermes activity")
	session := flags.String("codex-session", "", "only match one discovered native Codex session")
	codexOnly := flags.Bool("codex-only", false, "attribute only verified Codex sources; report other agent histories as deferred")
	backfill := flags.String("backfill", "", "reserved inclusive UTC activity date range YYYY-MM-DD..YYYY-MM-DD (not yet available)")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, "Usage: clockoli attribution sync [--consent-history] [--codex-only [--codex-session UUID] | --hermes-only] [--backfill YYYY-MM-DD..YYYY-MM-DD]")
		fmt.Fprintln(out, "Consent: collect Codex, Claude Code, Hermes and OpenCode histories and analyze bounded context with the authenticated Codex CLI. Local experimental host-read and privacy limitations apply.")
		fmt.Fprintln(out, "Historical --backfill is not yet available; a valid range returns partial without collecting it.")
		return 0
	} else if err != nil || flags.NArg() != 0 || *hermesOnly && *codexOnly {
		fmt.Fprintln(diag, "Invalid attribution sync arguments")
		return 2
	}
	badSelector := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "codex-session" && (!*codexOnly || !validCodexSession(*session)) {
			badSelector = true
		}
	})
	if badSelector {
		fmt.Fprintln(diag, "Expected --codex-only and a native session UUID")
		return 2
	}
	var backfillDates []string
	backfillRequested := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "backfill" {
			backfillRequested = true
		}
	})
	if backfillRequested {
		backfillDates = strings.Split(*backfill, "..")
		if len(backfillDates) != 2 {
			fmt.Fprintln(diag, "Invalid UTC backfill date range")
			return 2
		}
		if _, err := automaticActivityWindow("", time.Now(), backfillDates[0], backfillDates[1]); err != nil {
			fmt.Fprintln(diag, "Invalid UTC backfill date range")
			return 2
		}
	}
	path, err := attributionConsentPath()
	if err != nil {
		fmt.Fprintln(diag, "Unable to resolve private Clockoli configuration")
		return 1
	}
	allowed, err := attributionHistoryConsent(path, *consent)
	if err != nil {
		fmt.Fprintln(diag, "Unable to verify private history consent")
		return 1
	}
	if !allowed {
		return attributionResult(out, diag, attributionSyncReport("consent_required", "run_once_with_consent_history"), 0)
	}
	lock, err := lockSync(filepath.Dir(path))
	if err != nil {
		return attributionResult(out, diag, attributionSyncReport("partial", "sync_busy"), 1)
	}
	defer lock.Close()
	matchNow := true
	wait := attributionBridgeWait
	var previousCollection int64
	var changed map[string]bool
	if d != nil {
		if d.read() != nil {
			fmt.Fprintln(diag, "Invalid background state")
			return 1
		}
		engine := "mvp"
		if d.strategyD {
			engine = "strategy-d"
		}
		if (d.Engine != "" && d.Engine != engine) || (d.Engine == "" && d.strategyD) {
			d.Matching = 0
			d.Retry = true
			d.Groups = nil
		}
		d.Engine = engine
		now := time.Now()
		matchNow = d.due(now)
		previousCollection = d.Collection
		d.Direct = false
		// A pending nonce survives the timeout. Recheck the same handshake on
		// each wake without adding another three minutes to collection cadence.
		if d.Phase == "waiting" && d.Retry && d.Finished > 0 {
			wait = min(wait, 20*time.Second)
		}
		operation = &syncOperation{Started: now.UnixMilli(), responsive: d.interval <= 5*time.Minute}
		if operation.responsive {
			wait = min(wait, 65*time.Second)
		}
		if d.CompletionSince == 0 {
			d.CompletionSince = d.Matching
		}
		d.Started = now.UnixMilli()
		// Collection-only wakes must not repeat a previous pass's charges.
		d.Cases, d.Published, d.Withheld = 0, 0, 0
		d.Calls, d.Deferred, d.Groups = new(int), nil, nil
		if matchNow && !operation.responsive {
			d.ScheduledMatch = d.Started
		}
		d.Finished = 0
		d.Retry = matchNow
		d.stage("collecting")
		// Overlap a known-due challenge with collection. It grants no
		// authority and its failure must never stop local ingestion.
		if operation.responsive && matchNow && (len(d.Pending) > 0 || d.maintenanceDue() || d.Reason == "bridge_pending") {
			clockolitime.PrefetchBridgeRequest()
		}
		defer func() {
			if d.Phase == "collecting" || d.Phase == "matching" {
				d.Phase = "failed"
				d.Partial = true
			}
			d.catchUpBusyWake(operation, time.Now(), diag)
			d.Finished = time.Now().UnixMilli()
			operation.Finished = d.Finished
			if e := operation.save(d.root); e != nil {
				fmt.Fprintln(diag, "Private operational counters unavailable")
			}
			operation = nil
			if d.persist() != nil {
				result = 1
			}
		}()
	}
	if err := attributionPrivateDefaults(path); err != nil {
		fmt.Fprintln(diag, "Unable to initialize private attribution state")
		return 1
	}
	if d != nil && !d.ResponsesReady {
		d.ResponsesReady = refreshLinkedResponses(context.Background())
	}
	if len(backfillDates) != 0 {
		// Until every selected reader can reconcile this bounded native range,
		// never silently substitute the ordinary full-history collector.
		return attributionResult(out, diag, attributionSyncReport("partial", "backfill_collector_unavailable"), 1)
	}
	window, err := automaticActivityWindow(filepath.Dir(path), time.Now(), "", "")
	if err != nil {
		return attributionResult(out, diag, attributionSyncReport("partial", "activity_window_unavailable"), 1)
	}
	// Reuse the existing collector's four-harness discovery and incremental
	// source checkpoints rather than introducing an unrelated source parser.
	var collected bytes.Buffer
	var generic *genericPass
	var opt **genericPass
	if !*codexOnly && !*hermesOnly && *session == "" {
		opt = &generic
	}
	code := collectPass([]string{"collect", "--activity-start-utc", window.Start.Format(time.RFC3339Nano), "--activity-end-utc", window.End.Format(time.RFC3339Nano)}, &collected, diag, opt)
	if code != 0 {
		return attributionResult(out, diag, attributionSyncReport("partial", "collection_unavailable"), 1)
	}
	var report collectionReport
	if json.Unmarshal(collected.Bytes(), &report) != nil || report.State != "complete" && report.State != "unavailable" && report.State != "partial" {
		return attributionResult(out, diag, attributionSyncReport("partial", "collection_incomplete"), 1)
	}
	var priorSources []collectionHarness
	if d != nil {
		priorSources = d.Sources
		d.Sources = report.Harnesses
		d.Collection = time.Now().UnixMilli()
		operation.Collected = d.Collection
		d.Partial = d.Partial || report.State != "complete"
		if operation.responsive {
			changed = d.recordChanges(report.Harnesses, priorSources)
			if generic != nil && generic.grant.Provider == "codex" {
				if generic.stats.Sources != generic.stats.Unchanged {
					d.Pending["generic"] = true
					changed["generic"] = true
				}
			} else {
				delete(d.Pending, "generic")
			}
			for name := range d.Buffered {
				if d.Pending[name] {
					changed[name] = true
				}
			}
			d.Buffered = nil
			operation.completions(filepath.Join(d.root, "activity.sqlite"), previousCollection)
			if operation.Fresh > 0 {
				changed["codex"] = true
				d.Pending["codex"] = true
			}
			// Retry interrupted work promptly, without advancing the model
			// deadline or using the provider on a deterministic-only wake.
			matchNow, d.Direct = d.planFast(matchNow, changed)
			operation.Direct = d.Direct
			if matchNow && !d.Direct {
				d.ScheduledMatch = d.Started
			}
			d.Retry = matchNow
		}
		if !matchNow {
			if d.strategyD {
				strategyPublishAfterCollection(d, report, priorSources)
			}
			d.Phase = "collected"
			_, err = out.Write(collected.Bytes())
			if err != nil {
				return 1
			}
			return 0
		}
		d.Cases, d.Published, d.Withheld = 0, 0, 0
		d.Calls, d.Deferred, d.Groups = nil, nil, nil
		d.Reason = "bridge_pending"
		d.stage("waiting")
	}
	selected, deferred, err := automaticSyncSelectionForAgents(report, *codexOnly)
	if err != nil {
		return attributionResult(out, diag, attributionSyncReport("partial", "collection_incomplete"), 1)
	}
	if *hermesOnly {
		for _, item := range report.Harnesses {
			if item.Harness != "hermes" && selected[item.Harness] {
				deferred += item.Sources
				delete(selected, item.Harness)
			}
		}
	}
	// Collector Missing counts transitions, not sources still missing on a
	// later run. Keep the durable missing inventory in every partial report.
	missing, err := automaticPersistentMissingSources(context.Background(), filepath.Dir(path))
	if err != nil {
		return attributionResult(out, diag, attributionSyncReport("partial", "collection_incomplete"), 1)
	}
	transitions := 0
	for _, item := range report.Harnesses {
		transitions += item.Missing
	}
	if missing > transitions {
		deferred += missing - transitions
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var transport clockolitime.TransportSnapshot
	if d != nil {
		transport, err = awaitWithLocalMapping(ctx, d.root)
	} else {
		transport, err = clockolitime.AwaitBridgeTransport(ctx)
	}
	if err != nil {
		if errors.Is(err, clockolitime.ErrBridgeRetryable) {
			return attributionResult(out, diag, attributionSyncReport("partial", "time_snapshot_retryable"), 1)
		}
		return attributionResult(out, diag, attributionSyncReport("partial", "time_snapshot_unavailable"), 1)
	}
	if d != nil && d.strategyD {
		model, runner, e := strategyBackgroundRunner()
		if e != nil {
			d.Reason = "semantic_model_unavailable"
			return 1
		}
		semanticCtx, stop := context.WithTimeout(context.Background(), 15*time.Minute)
		defer stop()
		return strategyBackgroundMatch(semanticCtx, d, transport, d.root, report, selected, deferred, generic, window, model, runner, out, diag)
	}
	scopeFlags, scopeErr := automaticSyncScope(transport)
	if scopeErr != nil {
		return attributionResult(out, diag, attributionSyncReport("partial", "time_scope_ambiguous"), 1)
	}
	if generic != nil && !generic.authorized(scopeFlags.prepare) {
		generic = nil
	}
	if d != nil {
		if generic != nil {
			selected["generic"] = true
		}
		repo := transport.Repository
		if d.Repo != repo.ID || d.Branch != repo.Branch || d.Login != repo.StorageLogin {
			d.dailyHealth = dailyHealth{Repo: repo.ID, Branch: repo.Branch, Login: repo.StorageLogin, Collection: d.Collection, Partial: true}
		}
		operation.Bridge = time.Now().UnixMilli()
		if !d.Direct || len(operation.fresh) == 0 && !d.Recent {
			operation.completions(filepath.Join(d.root, "activity.sqlite"), d.CompletionSince)
		}
		if operation.responsive {
			signature := catalogSignature(transport)
			maintenance := d.maintenanceDue() || signature == "" || signature != d.Catalog
			if !maintenance || d.Direct {
				d.Partial = true
				for agent := range selected {
					if !d.Pending[agent] || d.Direct && len(changed) > 0 && !changed[agent] && !(agent == "codex" && d.Recent) {
						delete(selected, agent)
					}
				}
			}
			if !d.Direct && maintenance {
				d.Catalog = signature
				d.Maintenance = d.Started
			}
		}
		d.Reason = ""
		d.stage("matching")
		ok := d.runGroups(selected, deferred, func(agent string) (dailyMatch, int) {
			var buf bytes.Buffer
			if agent == "generic" {
				rc := generic.match(transport, window, &buf, diag)
				var pass dailyMatch
				if json.Unmarshal(buf.Bytes(), &pass) != nil {
					return dailyMatch{State: "partial", Reason: "generic_preparation_incomplete"}, 1
				}
				return pass, rc
			}
			catchUpAppends(context.Background(), agent, window, &report)
			// Pass the ordinary automatic selector a complete harness. Never
			// narrow to a session, a particular task, or a diagnostic inventory.
			rc := runAutomaticAttributionSyncSelected(transport, path, report, map[string]bool{agent: true}, 0, &buf, diag)
			var pass dailyMatch
			if json.Unmarshal(buf.Bytes(), &pass) != nil {
				return dailyMatch{State: "failed", Reason: "invalid_report"}, 1
			}
			// Publish verified fresh Codex work before independent historical
			// groups. The final projection still runs, even if this one fails.
			if (operation.Fresh > 0 || operation.responsive) && pass.Published > 0 && len(selected) > 1 && (rc == 0 || pass.Reason == "sources_deferred_retryable") {
				at := time.Now()
				if _, _, e := publishCalendarAt(transport, at, true); e == nil {
					d.Publication = at.UnixMilli()
					d.Partial = true
					operation.EarlyPublication = time.Now().UnixMilli()
				}
			}
			return pass, rc
		})
		_ = json.NewEncoder(out).Encode(d.Groups)
		if !ok {
			return 1
		}
		expected := 4
		if selected["generic"] {
			expected++
		}
		d.Partial = d.Partial || report.State != "complete" || !d.ResponsesReady || d.Direct || len(selected) < expected
		now := time.Now()
		if !d.Direct {
			d.Matching = now.UnixMilli()
		}
		// Never replace a historical export just because an interrupted pass
		// has not revalidated its sources yet.
		_, limited, exportErr := publishCalendarAt(transport, now, d.Partial)
		d.Partial = d.Partial || limited
		if exportErr != nil {
			if d.Reason == "" {
				d.Reason = "export_unavailable"
			}
			d.Phase = "partial"
			d.Partial = true
			return 1
		}
		d.Publication = now.UnixMilli()
		operation.Published = time.Now().UnixMilli()
		// A source that changed before admission or lost its queue slot gets
		// another opportunity on the next collection wake, not a full interval later.
		d.Retry = operation.Missed > 0 || d.Groups["codex"].Reason == "source_selection_changed"
		if operation.responsive {
			if !d.Direct {
				for name, g := range d.Groups {
					if g.State == "complete" || g.Reason == "sources_deferred_retryable" {
						if name != "codex" || !d.Retry && !operation.moreRecent {
							delete(d.Pending, name)
						}
					}
				}
			}
			if selected["codex"] && (!d.Direct || len(operation.fresh) == 0) {
				d.Recent = operation.moreRecent
			}
			if d.Retry || operation.moreRecent || d.Recent {
				d.Pending["codex"] = true
			}
		}
		if !d.Retry && !d.Direct {
			d.CompletionSince = d.Started
		}
		d.Phase = "ready"
		if d.Partial {
			d.Phase = "partial"
		}
		return 0
	}
	code = runAutomaticAttributionSyncSelected(transport, path, report, selected, deferred, out, diag, *session)
	if generic != nil && generic.match(transport, window, io.Discard, diag) != 0 {
		fmt.Fprintln(diag, "Authorized generic matching incomplete")
		code = 1
	}
	// A partial pass can still contain verified tasks. Export only the current
	// publications, independently of discovery coverage and inference success.
	if _, err := publishTaskCalendar(transport); err != nil {
		fmt.Fprintln(diag, "Local task calendar unavailable")
	}
	return code
}

func automaticPersistentMissingSources(ctx context.Context, root string) (int, error) {
	store, err := activitystore.OpenExisting(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		return 0, err
	}
	defer store.Close()
	summary, err := store.Summary(ctx)
	if err != nil {
		return 0, err
	}
	missing := 0
	for _, outcome := range summary.Outcomes {
		if outcome.SourceStatus == "missing" {
			if outcome.Count < 0 || int64(int(outcome.Count)) != outcome.Count || int64(missing)+outcome.Count > int64(^uint(0)>>1) {
				return 0, errors.New("invalid missing source count")
			}
			missing += int(outcome.Count)
		}
	}
	return missing, nil
}

// Only independently complete and present histories may enter inference.
// Missing and partial histories remain in the collector ledger for retry.
func automaticSyncSelection(report collectionReport) (map[string]bool, int, error) {
	return automaticSyncSelectionForAgents(report, false)
}

func automaticSyncSelectionForAgents(report collectionReport, codexOnly bool) (map[string]bool, int, error) {
	selected := map[string]bool{}
	seen := map[string]bool{}
	deferred := 0
	for _, item := range report.Harnesses {
		switch item.Harness {
		case "codex", "claude", "hermes", "opencode":
		default:
			return nil, 0, errors.New("unknown harness")
		}
		if seen[item.Harness] || item.Sources < 0 || item.Missing < 0 {
			return nil, 0, errors.New("invalid collection inventory")
		}
		seen[item.Harness] = true
		if item.Sources > 0 && (!codexOnly || item.Harness == "codex") && (item.State == "complete" && item.ErrorCode == "" || item.Harness != "hermes" && item.State == "partial" && item.ErrorCode != "discovery" && item.ErrorCode != "mixed_formats") {
			selected[item.Harness] = true
			deferred += item.Missing
		} else {
			deferred += item.Sources + item.Missing
		}
	}
	if len(seen) != 4 {
		return nil, 0, errors.New("incomplete collection inventory")
	}
	return selected, deferred, nil
}

// A complete collector run still does not establish a native activity join.
// Source-map construction validates SQLite user parts and rejects legacy JSON.
func attributionSyncMatchingGap(report collectionReport) string {
	for _, source := range report.Harnesses {
		if source.Missing != 0 {
			return "collection_incomplete"
		}
	}
	return ""
}

// activityWindow is a half-open UTC interval. The default lower bound is
// create-once state; explicit historical backfill never moves that bound.
type activityWindow struct{ Start, End time.Time }

const activityWindowFile = "initial-activity-window-utc"
const activityDay = "2006-01-02"

// automaticActivityWindow pins the first seven-day lower bound before source
// discovery. A backfill is an inclusive UTC calendar-date pair, independent of
// both this durable bound and the human work-record dates.
func automaticActivityWindow(root string, now time.Time, backfillStart, backfillEnd string) (activityWindow, error) {
	if backfillStart != "" || backfillEnd != "" {
		start, err := time.Parse(activityDay, backfillStart)
		if err != nil || start.Format(activityDay) != backfillStart {
			return activityWindow{}, errors.New("invalid backfill start")
		}
		end, err := time.Parse(activityDay, backfillEnd)
		if err != nil || end.Format(activityDay) != backfillEnd || end.Before(start) || end.After(now.UTC().Truncate(24*time.Hour)) {
			return activityWindow{}, errors.New("invalid backfill end")
		}
		return activityWindow{start, end.Add(24 * time.Hour)}, nil
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || privatefs.Perm(root, info) != 0700 {
		return activityWindow{}, errors.New("unsafe activity window directory")
	}
	path := filepath.Join(root, activityWindowFile)
	start := now.UTC().Add(-7 * 24 * time.Hour)
	info, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		file, createErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if createErr == nil {
			_, createErr = file.WriteString(start.Format(time.RFC3339Nano) + "\n")
			if createErr == nil {
				createErr = file.Sync()
			}
			if closeErr := file.Close(); createErr == nil {
				createErr = closeErr
			}
			if createErr != nil {
				return activityWindow{}, errors.New("unable to persist activity window")
			}
			directory, openErr := os.Open(root)
			if openErr != nil {
				return activityWindow{}, openErr
			}
			openErr = privatefs.SyncDirectory(directory)
			if closeErr := directory.Close(); openErr == nil {
				openErr = closeErr
			}
			if openErr != nil {
				return activityWindow{}, openErr
			}
		} else if !errors.Is(createErr, os.ErrExist) {
			return activityWindow{}, errors.New("unable to persist activity window")
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() < 21 || info.Size() > 36 {
		return activityWindow{}, errors.New("unsafe activity window")
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 21 || len(data) > 36 || data[len(data)-1] != '\n' {
		return activityWindow{}, errors.New("invalid activity window")
	}
	start, err = time.Parse(time.RFC3339Nano, string(data[:len(data)-1]))
	if err != nil || start.Location() != time.UTC || start.Format(time.RFC3339Nano) != string(data[:len(data)-1]) || start.After(now.UTC()) {
		return activityWindow{}, errors.New("invalid activity window")
	}
	return activityWindow{start, now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)}, nil
}

// Scope comes only from the sealed bridge and the independent activity window.
func automaticSyncScope(t clockolitime.TransportSnapshot) (attributionRunFlags, error) {
	now := time.Now().UTC().Truncate(24 * time.Hour)
	window := activityWindow{now.Add(-7 * 24 * time.Hour), now.Add(24 * time.Hour)}
	if consent, err := attributionConsentPath(); err == nil {
		anchor := filepath.Join(filepath.Dir(consent), activityWindowFile)
		if _, err := os.Lstat(anchor); err == nil {
			window, err = automaticActivityWindow(filepath.Dir(consent), now, "", "")
			if err != nil {
				return attributionRunFlags{}, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return attributionRunFlags{}, err
		}
	}
	return automaticSyncScopeForWindow(t, window)
}

// automaticSyncScopeForWindow is the normal-sync handoff. Task records validate
// actor identity only; their dates never constrain the activity cohort.
func automaticSyncScopeForWindow(t clockolitime.TransportSnapshot, window activityWindow) (attributionRunFlags, error) {
	if t.Snapshot.Completeness != clockolitime.Complete || len(t.Actors) != 1 || t.Repository.ID <= 0 || t.Repository.Branch == "" || t.Repository.StorageLogin == "" || len(t.Snapshot.Records) == 0 {
		return attributionRunFlags{}, errors.New("incomplete time scope")
	}
	a := t.Actors[0]
	if a.Name != t.Repository.StorageLogin || a.Kind == "" || a.ID == "" {
		return attributionRunFlags{}, errors.New("ambiguous actor")
	}
	for _, r := range t.Snapshot.Records {
		if r.ActorKind != a.Kind || r.ActorID != a.ID || r.URL == "" || r.StartUTC.IsZero() || !r.EndUTC.After(r.StartUTC) {
			return attributionRunFlags{}, errors.New("incomplete actor projection")
		}
	}
	if window.Start.IsZero() || !window.Start.Before(window.End) || window.Start.Location() != time.UTC || window.End.Location() != time.UTC {
		return attributionRunFlags{}, errors.New("invalid activity window")
	}
	c := attributionRunFlags{provider: "codex", complete: true}
	c.prepare = AttributionRunPreparation{Directory: t.Directory, StorageLogin: t.Repository.StorageLogin,
		Destination: "github:" + strconv.FormatInt(t.Repository.ID, 10) + ":" + t.Repository.Branch,
		ActorKind:   a.Kind, ActorID: a.ID, AttestUnfiltered: true,
		CohortStartUTC: window.Start.Format("2006-01-02T15:04:05.000Z"),
		CutoffUTC:      window.End.Format("2006-01-02T15:04:05.000Z")}
	return c, nil
}

func attributionSyncReport(state, reason string) attributionReport {
	return attributionReport{State: state, Reason: reason, Histories: []string{"codex", "claude", "hermes", "opencode"}, InferenceProvider: "codex"}
}
