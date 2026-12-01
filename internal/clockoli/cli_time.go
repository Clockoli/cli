package clockoli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// An explicit immutable time-repository ID is necessary: a local export path
// or Git remote name cannot identify a destination across moves or renames.
func validTimeDestination(value string) bool {
	text, ok := strings.CutPrefix(value, "github:")
	if !ok || text == "" {
		return false
	}
	id, err := strconv.ParseInt(text, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == text
}

func runTimeImport(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	source := flags.String("source", "", "local Clockoli v1 monthly file or user-branch directory")
	destination := flags.String("destination", "", "immutable time-repository ID: github:<numeric-id>")
	complete := flags.Bool("complete", false, "assert complete authoritative user-branch snapshot")
	dbPath := flags.String("db", "", "local private activity database")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *source == "" || !validTimeDestination(*destination) {
		fmt.Fprintln(stderr, "Invalid import arguments; supply --source and --destination github:<numeric-id>")
		return 2
	}
	// Parse and validate the entire local input before touching the private DB.
	snapshot, err := clockolitime.Load(*source, *complete)
	if err != nil {
		fmt.Fprintln(stderr, "Clockoli input is invalid or incomplete")
		return 1
	}
	inputs := make([]activitystore.TimeEntryInput, 0, len(snapshot.Entries))
	for _, entry := range snapshot.Entries {
		inputs = append(inputs, activitystore.TimeEntryInput{
			RecordID: entry.RecordID, TaskKind: entry.TaskKind, TaskID: entry.TaskID,
			TaskURL: entry.TaskURL, Repository: entry.Repository, UpdatedAt: entry.UpdatedAt,
			StartMS: entry.StartMS, EndMS: entry.EndMS,
		})
	}
	opts := activitystore.Options{DBPath: *dbPath}
	if *dbPath != "" {
		opts.ConfigDir = filepath.Dir(*dbPath)
	}
	ctx := context.Background()
	store, err := activitystore.Open(ctx, opts)
	if err != nil {
		fmt.Fprintln(stderr, "Unable to open private activity storage")
		return 1
	}
	defer store.Close() //nolint:errcheck
	result, err := store.ImportTime(ctx, *destination, snapshot.ActorKind, snapshot.ActorID, inputs, snapshot.Complete)
	if err != nil {
		fmt.Fprintln(stderr, "Unable to commit Clockoli time import")
		return 1
	}
	state := "partial"
	if result.Complete {
		state = "complete"
	}
	if err := json.NewEncoder(stdout).Encode(struct {
		State           string                         `json:"state"`
		Import          activitystore.TimeImportResult `json:"import"`
		RunningExcluded int                            `json:"running_excluded"`
	}{State: state, Import: result, RunningExcluded: snapshot.RunningExcluded}); err != nil {
		fmt.Fprintln(stderr, "Unable to write import report")
		return 1
	}
	return 0
}
