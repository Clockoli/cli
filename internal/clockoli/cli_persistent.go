package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/Clockoli/cli/internal/activitystore"
)

// Read commands must never initialize a key, database, directory, or schema.
func runPersistentRead(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "existing local activity database")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Invalid read command arguments")
		return 2
	}
	opts := activitystore.Options{DBPath: *path}
	if *path != "" {
		opts.ConfigDir = filepath.Dir(*path)
	}
	store, err := activitystore.OpenExisting(context.Background(), opts)
	if errors.Is(err, activitystore.ErrUninitialized) {
		if err := json.NewEncoder(stdout).Encode(struct {
			State string `json:"state"`
		}{State: "uninitialized"}); err != nil {
			fmt.Fprintln(stderr, "Unable to write activity report")
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "Unable to read local activity storage")
		return 1
	}
	defer store.Close() //nolint:errcheck
	summary, err := store.Summary(context.Background())
	if err != nil {
		fmt.Fprintln(stderr, "Unable to read activity summary")
		return 1
	}
	state := "complete"
	if summary.Unavailable {
		state = "unavailable"
	} else if summary.Partial {
		state = "partial"
	}
	report := struct {
		State   string                `json:"state"`
		Summary activitystore.Summary `json:"summary"`
	}{State: state, Summary: summary}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "Unable to write activity report")
		return 1
	}
	return 0
}
