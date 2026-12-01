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
)

// Attribution reads only the private normalized database. It never opens
// original agent journals or a remote issue-tracker connection.
func runTimeAttribution(args []string, stdout, stderr io.Writer) int {
	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("db", "", "existing local activity database")
	days := flags.Int("days", 7, "rolling UTC reconciliation/report window")
	at := flags.String("at", "", "historical window end (RFC3339)")
	limit := flags.Int("limit", 512, "maximum bounded matching work units")
	afterMS := flags.Int64("after-ms", -1, "candidate page cursor timestamp")
	afterID := flags.String("after-id", "", "candidate page cursor observation handle")
	observation := flags.String("observation", "", "local opaque observation handle")
	task := flags.String("task", "", "local opaque task handle")
	action := flags.String("action", "", "confirm, reject or unreject")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *days < 1 || *days > 3650 || *limit < 1 || *limit > 4096 || command == "candidates" && (*limit > 1000 || (*afterMS == -1) != (*afterID == "") || *afterMS < -1) || command != "candidates" && (*afterMS != -1 || *afterID != "") {
		fmt.Fprintln(stderr, "Invalid attribution arguments")
		return 2
	}
	end := time.Now().UTC()
	if *at != "" {
		parsed, err := time.Parse(time.RFC3339, *at)
		if err != nil {
			fmt.Fprintln(stderr, "Invalid --at timestamp")
			return 2
		}
		end = parsed.UTC()
	}
	lower := end.AddDate(0, 0, -*days).UnixMilli()
	upper := end.UnixMilli()
	if lower < 0 || upper <= lower || (command == "explain" || command == "decide") && *observation == "" || command == "decide" && (*task == "" || *action != "confirm" && *action != "reject" && *action != "unreject") {
		fmt.Fprintln(stderr, "Invalid attribution arguments")
		return 2
	}
	opts := activitystore.Options{DBPath: *path}
	if *path != "" {
		opts.ConfigDir = filepath.Dir(*path)
	}
	ctx := context.Background()
	var store *activitystore.Store
	var err error
	if command == "report" || command == "explain" || command == "candidates" {
		store, err = activitystore.OpenExisting(ctx, opts)
	} else {
		store, err = activitystore.OpenExistingWritable(ctx, opts)
	}
	if errors.Is(err, activitystore.ErrUninitialized) && command == "report" {
		if json.NewEncoder(stdout).Encode(map[string]string{"state": "uninitialized"}) != nil {
			fmt.Fprintln(stderr, "Unable to write attribution report")
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "Unable to open existing private activity storage")
		return 1
	}
	defer store.Close() //nolint:errcheck
	var value any
	switch command {
	case "match":
		value, err = store.ReconcileTime(ctx, lower, upper, *limit)
	case "report":
		value, err = store.TimeReport(ctx, lower, upper)
	case "candidates":
		value, err = store.ListTimeDecisions(ctx, lower, upper, *limit, *afterMS, *afterID)
	case "explain":
		value, err = store.ExplainTime(ctx, *observation)
	case "decide":
		err = store.DecideTime(ctx, *observation, *task, *action)
		value = map[string]string{"state": "updated"}
	default:
		fmt.Fprintln(stderr, "Unknown Clockoli command")
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "Unable to evaluate local attribution")
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(value); err != nil {
		fmt.Fprintln(stderr, "Unable to write attribution report")
		return 1
	}
	return 0
}
