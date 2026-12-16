package clockoli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/Clockoli/cli/pkg/ai"
)

// An opt-in local diagnostic. Keep it outside the automatic inventory and
// matching consent boundary. Never expose source values in output or errors.
func runGenericScan(args []string, out, diag io.Writer) int {
	flags := flag.NewFlagSet("scan-generic", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	list := flags.Bool("list", false, "")
	agent := flags.String("harness", "", "")
	after := flags.String("since", "", "")
	names := ai.GenericAgents()
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 ||
		(*list && flags.NFlag() != 1) || (!*list && *agent != "all" && !slices.Contains(names, *agent)) {
		fmt.Fprintln(diag, "Usage: clockoli scan-generic --list | --harness NAME|all [--since RFC3339]")
		return 2
	}
	enc := json.NewEncoder(out)
	if *list {
		if enc.Encode(names) != nil {
			return 1
		}
		return 0
	}
	var since time.Time
	if *after != "" {
		var err error
		since, err = time.Parse(time.RFC3339, *after)
		if err != nil {
			fmt.Fprintln(diag, "Invalid --since timestamp")
			return 2
		}
	}
	if *agent != "all" {
		names = []string{*agent}
	}
	status := 0
	reports := make([]ai.GenericReport, 0, len(names))
	for _, name := range names {
		report, err := ai.ScanGeneric(context.Background(), name, since, nil)
		if err != nil {
			status = 1
		}
		reports = append(reports, report)
	}
	if enc.Encode(reports) != nil {
		return 1
	}
	return status
}
