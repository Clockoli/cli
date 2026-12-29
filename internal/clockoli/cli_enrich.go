package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// The command reads a bounded first metadata line only from already-collected
// Codex sources in a selected window. It does not reparse agent history or
// change normalized observations, usage counters, or source cursors.
const enrichmentDeadline = 60 * time.Second

type timeEnrichmentReport struct {
	State        string `json:"state"`
	Sources      int    `json:"sources"`
	Relevant     int    `json:"relevant"`
	Enriched     int    `json:"enriched"`
	NoRepository int    `json:"no_repository"`
	Failed       int    `json:"failed"`
	Remaining    int    `json:"remaining"`
	ErrorCode    string `json:"error_code,omitempty"`
}

func runTimeEnrichment(args []string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), enrichmentDeadline)
	defer cancel()
	return runTimeEnrichmentWithContext(ctx, args, stdout, stderr)
}

func runTimeEnrichmentWithContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("enrich", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "existing private activity database")
	days := flags.Int("days", 30, "bounded lookback days")
	at := flags.String("at", "", "historical UTC window end")
	limit := flags.Int("limit", 128, "maximum relevant sources to inspect")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(stdout, "Usage: clockoli enrich [--days 30] [--limit 128] [--at RFC3339] [--db PATH]\n--limit bounds relevant source metadata reads, not Codex-root discovery or database lookups; the operation also has a 60-second deadline.")
		return 0
	} else if err != nil || flags.NArg() != 0 || *days < 1 || *days > 3650 || *limit < 1 || *limit > 512 {
		fmt.Fprintln(stderr, "Invalid enrichment arguments")
		return 2
	}
	end := time.Now().UTC()
	if *at != "" {
		parsed, err := time.Parse(time.RFC3339, *at)
		if err != nil {
			fmt.Fprintln(stderr, "Invalid enrichment timestamp")
			return 2
		}
		end = parsed.UTC()
	}
	lower, upper := end.AddDate(0, 0, -*days).UnixMilli(), end.UnixMilli()
	if lower < 0 || upper <= lower {
		fmt.Fprintln(stderr, "Invalid enrichment window")
		return 2
	}
	sources, err := ai.LocalCodexSources(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return writeEnrichmentReport(timeEnrichmentReport{State: "partial", ErrorCode: "discovery"}, stdout, stderr)
		}
		fmt.Fprintln(stderr, "Unable to discover local Codex sources")
		return 1
	}
	report := timeEnrichmentReport{State: "unavailable", Sources: len(sources)}
	if ctx.Err() != nil {
		report.State, report.Remaining, report.ErrorCode = "partial", len(sources), "budget"
		return writeEnrichmentReport(report, stdout, stderr)
	}
	if len(sources) == 0 {
		return writeEnrichmentReport(report, stdout, stderr)
	}
	opts := activitystore.Options{DBPath: *path}
	if *path != "" {
		opts.ConfigDir = filepath.Dir(*path)
	}
	store, err := activitystore.OpenExistingWritable(ctx, opts)
	if errors.Is(err, activitystore.ErrUpgradeRequired) {
		// The existing private store was verified before allowing an explicit
		// schema upgrade. Never create a new DB while enriching old sources.
		store, err = activitystore.Open(ctx, opts)
	}
	if errors.Is(err, activitystore.ErrUninitialized) {
		report.State = "uninitialized"
		return writeEnrichmentReport(report, stdout, stderr)
	}
	if err != nil {
		fmt.Fprintln(stderr, "Unable to open private activity storage")
		return 1
	}
	defer store.Close() //nolint:errcheck
	report.State = "complete"
	for index, source := range sources {
		if ctx.Err() != nil {
			report.Remaining += len(sources) - index
			break
		}
		id, e := store.SourceID("codex", "jsonl", source.Path)
		if e != nil {
			report.Failed++
			report.Remaining++
			continue
		}
		needed, e := store.TimeSourceEvidenceNeeded(ctx, id, lower, upper)
		if e != nil {
			report.Failed++
			report.Remaining++
			continue
		}
		if !needed {
			continue
		}
		report.Relevant++
		if report.Enriched+report.Failed >= *limit {
			report.Remaining++
			continue
		}
		cursor, present, e := store.Cursor(ctx, id)
		if e == nil && (!present || cursor.Generation <= 0 || cursor.Status != "complete") {
			e = errors.New("uncommitted Codex source")
		}
		committed := ai.ClockoliJSONLCursor{Offset: cursor.Offset, PrefixSHA256: cursor.Fingerprint, SourceSize: cursor.SourceSize, SourceID: cursor.SourceIdentity}
		if e == nil {
			e = ai.VerifyLocalCodexContextSource(ctx, source, committed)
		}
		var metadata ai.CodexContext
		if e == nil {
			metadata, e = ai.ReadLocalCodexContext(ctx, source)
		}
		if e == nil {
			e = ai.VerifyLocalCodexContextSource(ctx, source, committed)
		}
		if e == nil {
			sessionID := store.ScopedID("session", "codex", metadata.SessionID)
			e = store.UpsertTimeSourceEvidence(ctx, id, sessionID, &cursor, metadata.StartedMS, metadata.Repository, metadata.BranchIssue)
		}
		if e != nil {
			report.Failed++
			report.Remaining++
			continue
		}
		report.Enriched++
		if metadata.Repository == "" {
			report.NoRepository++
		}
	}
	if ctx.Err() != nil {
		report.State, report.ErrorCode = "partial", "budget"
	} else if report.Failed != 0 {
		report.State, report.ErrorCode = "partial", "metadata"
	} else if report.Remaining != 0 {
		report.State, report.ErrorCode = "partial", "budget"
	}
	return writeEnrichmentReport(report, stdout, stderr)
}

func writeEnrichmentReport(value timeEnrichmentReport, stdout, stderr io.Writer) int {
	if err := json.NewEncoder(stdout).Encode(value); err != nil {
		fmt.Fprintln(stderr, "Unable to write enrichment report")
		return 1
	}
	if value.State == "partial" {
		return 1
	}
	return 0
}
