package clockoli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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
	if runtime.GOOS == "windows" {
		return false, errors.New("consent storage requires a protected local directory")
	}
	parent := filepath.Dir(path)
	for _, directory := range []string{filepath.Dir(parent), parent} {
		if dir, err := os.Lstat(directory); err == nil {
			if !dir.IsDir() || dir.Mode().Perm() != 0700 {
				return false, errors.New("unsafe history consent directory")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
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
	if err := os.MkdirAll(parent, 0700); err != nil {
		return false, err
	}
	for _, directory := range []string{filepath.Dir(parent), parent} {
		dir, err := os.Lstat(directory)
		if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0700 {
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
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 32 {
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
	if err := os.Mkdir(cache, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(cache)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("unsafe private cache")
	}
	return nil
}

// The extension polls the folder on an alarm, then reads the complete personal
// time snapshot. Three seconds is not enough for either operation in a live run.
var attributionBridgeWait = 3 * time.Minute

func runAttributionSync(args []string, out, diag io.Writer) int {
	flags := flag.NewFlagSet("attribution sync", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	consent := flags.Bool("consent-history", false, "allow collection of Codex, Claude, Hermes and OpenCode history and inference with the authenticated Codex CLI")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, "Usage: clockoli attribution sync [--consent-history]")
		fmt.Fprintln(out, "Consent: collect Codex, Claude Code, Hermes and OpenCode histories and analyze bounded context with the authenticated Codex CLI. Local experimental host-read and privacy limitations apply.")
		return 0
	} else if err != nil || flags.NArg() != 0 {
		fmt.Fprintln(diag, "Invalid attribution sync arguments")
		return 2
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
	if err := attributionPrivateDefaults(path); err != nil {
		fmt.Fprintln(diag, "Unable to initialize private attribution state")
		return 1
	}
	// Reuse the existing collector's four-harness discovery and incremental
	// source checkpoints rather than introducing an unrelated source parser.
	var collected bytes.Buffer
	code := runPersistentCollect([]string{"collect"}, &collected, diag)
	if code != 0 {
		return attributionResult(out, diag, attributionSyncReport("partial", "collection_unavailable"), 1)
	}
	var report collectionReport
	if json.Unmarshal(collected.Bytes(), &report) != nil || report.State != "complete" && report.State != "unavailable" && report.State != "partial" {
		return attributionResult(out, diag, attributionSyncReport("partial", "collection_incomplete"), 1)
	}
	selected, deferred, err := automaticSyncSelection(report)
	if err != nil {
		return attributionResult(out, diag, attributionSyncReport("partial", "collection_incomplete"), 1)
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
	ctx, cancel := context.WithTimeout(context.Background(), attributionBridgeWait)
	defer cancel()
	transport, err := clockolitime.AwaitBridgeTransport(ctx)
	if err != nil {
		return attributionResult(out, diag, attributionSyncReport("partial", "time_snapshot_unavailable"), 1)
	}
	if _, err := automaticSyncScope(transport); err != nil {
		return attributionResult(out, diag, attributionSyncReport("partial", "time_scope_ambiguous"), 1)
	}
	return runAutomaticAttributionSyncSelected(transport, path, report, selected, deferred, out, diag)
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
		if item.Sources > 0 && (item.State == "complete" && item.ErrorCode == "" || item.Harness != "hermes" && item.State == "partial" && item.ErrorCode != "discovery" && item.ErrorCode != "mixed_formats") {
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

// Scope comes only from the sealed bridge, never from a guessed account,
// source repository, or truncated subset of the actors in a transport.
func automaticSyncScope(t clockolitime.TransportSnapshot) (attributionRunFlags, error) {
	if t.Snapshot.Completeness != clockolitime.Complete || len(t.Actors) != 1 || t.Repository.ID <= 0 || t.Repository.Branch == "" || t.Repository.StorageLogin == "" || len(t.Snapshot.Records) == 0 {
		return attributionRunFlags{}, errors.New("incomplete time scope")
	}
	a := t.Actors[0]
	if a.Name != t.Repository.StorageLogin || a.Kind == "" || a.ID == "" {
		return attributionRunFlags{}, errors.New("ambiguous actor")
	}
	start := t.Snapshot.Records[0].StartUTC
	for _, r := range t.Snapshot.Records {
		if r.ActorKind != a.Kind || r.ActorID != a.ID || r.URL == "" || r.StartUTC.IsZero() || !r.EndUTC.After(r.StartUTC) {
			return attributionRunFlags{}, errors.New("incomplete actor projection")
		}
		if r.StartUTC.Before(start) {
			start = r.StartUTC
		}
	}
	// A stable next-UTC-day boundary includes history up to this invocation,
	// while preserving same-day exact-replay keys.
	cutoff := time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	if !start.Before(cutoff) {
		return attributionRunFlags{}, errors.New("future time cohort")
	}
	c := attributionRunFlags{provider: "codex", complete: true}
	c.prepare = AttributionRunPreparation{Directory: t.Directory, StorageLogin: t.Repository.StorageLogin,
		Destination: "github:" + strconv.FormatInt(t.Repository.ID, 10) + ":" + t.Repository.Branch,
		ActorKind:   a.Kind, ActorID: a.ID, AttestUnfiltered: true,
		CohortStartUTC: start.UTC().Format("2006-01-02T15:04:05.000Z"),
		CutoffUTC:      cutoff.Format("2006-01-02T15:04:05.000Z")}
	return c, nil
}

func attributionSyncReport(state, reason string) attributionReport {
	return attributionReport{State: state, Reason: reason, Histories: []string{"codex", "claude", "hermes", "opencode"}, InferenceProvider: "codex"}
}
