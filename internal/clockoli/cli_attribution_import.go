package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
)

type timeImportReport struct {
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Records int    `json:"records"`
}

func safeImportScopeValue(v string, max int) bool {
	if v == "" || len(v) > max || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
		return false
	}
	for _, r := range v {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

// runAttributionImport consumes only an explicit local export and an initialized
// private database. The independently supplied attestation authorizes deletion;
// a parser's complete marker and internally consistent index cannot do so.
func runAttributionImport(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("attribution import", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	db := flags.String("db", "", "existing private activity database")
	directory := flags.String("directory", "", "explicit authorized local export directory")
	login := flags.String("storage-login", "", "Clockoli storage login")
	destination := flags.String("destination", "", "logical time-repository destination identifier")
	actorKind := flags.String("actor-kind", "", "record actor kind")
	actorID := flags.String("actor-id", "", "record actor identity")
	complete := flags.Bool("complete", false, "complete snapshot (may reconcile deletions)")
	attested := flags.Bool("attest-unfiltered", false, "independently attest the export contains the entire unfiltered destination/actor history")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *db == "" || !filepath.IsAbs(*db) || !filepath.IsAbs(*directory) || !safeImportScopeValue(*destination, 2048) || !safeImportScopeValue(*actorKind, 96) || !safeImportScopeValue(*actorID, 256) || *login == "" || (*complete != *attested) {
		fmt.Fprintln(stderr, "Import requires absolute --db and --directory, --storage-login, --destination, --actor-kind, --actor-id; --complete requires --attest-unfiltered")
		return 2
	}
	marker := clockolitime.Partial
	if *complete {
		marker = clockolitime.Complete
	}
	snapshot, err := clockolitime.LoadDirectory(*directory, *login, marker)
	if err != nil {
		return timeImportResult(stdout, stderr, timeImportReport{State: "rejected", Reason: "invalid_snapshot"}, 1)
	}
	// Validate actor scope before opening a writable store. The store repeats
	// full record validation inside its atomic import transaction.
	for _, record := range snapshot.Records {
		if record.ActorKind != *actorKind || record.ActorID != *actorID {
			return timeImportResult(stdout, stderr, timeImportReport{State: "rejected", Reason: "actor_scope_mismatch"}, 1)
		}
	}
	scope := activitystore.TimeImportScope{Destination: *destination, StorageLogin: *login, ActorKind: *actorKind, ActorID: *actorID, CompleteIndexValidated: *complete && *attested}
	ctx := context.Background()
	// Probe the existing private store before allowing the storage API to
	// migrate it. Open alone would create a new database for a missing path.
	store, err := activitystore.OpenExistingWritable(ctx, attributionOptions(*db))
	if errors.Is(err, activitystore.ErrUpgradeRequired) {
		store, err = activitystore.Open(ctx, attributionOptions(*db))
	}
	if errors.Is(err, activitystore.ErrUninitialized) {
		return timeImportResult(stdout, stderr, timeImportReport{State: "unavailable", Reason: "uninitialized"}, 1)
	}
	if err != nil {
		return timeImportResult(stdout, stderr, timeImportReport{State: "unavailable", Reason: "storage_unavailable"}, 1)
	}
	defer store.Close() //nolint:errcheck
	if err := store.ImportClockoliSnapshot(ctx, scope, snapshot); err != nil {
		return timeImportResult(stdout, stderr, timeImportReport{State: "rejected", Reason: "import_failed"}, 1)
	}
	return timeImportResult(stdout, stderr, timeImportReport{State: string(marker), Records: len(snapshot.Records)}, 0)
}

func timeImportResult(stdout, stderr io.Writer, report timeImportReport, code int) int {
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "Unable to write import report")
		return 1
	}
	return code
}
