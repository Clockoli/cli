package clockoli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
)

// runAttributionPortOffline translates the frozen Python retrieval, privacy
// preflight and single provider-request construction without invoking Codex.
// The output is private and create-once; stdout never contains activity text.
func runAttributionPortOffline(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("attribution port-offline", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	activity := flags.String("activity-db", "", "explicit local activity snapshot")
	manifest := flags.String("manifest", "", "explicit local task selection")
	graph := flags.String("graph", "", "explicit retrospective relationship graph")
	cohortStart := flags.String("cohort-start-utc", "", "UTC lower bound (empty retains frozen offline cohort)")
	cutoff := flags.String("cutoff-utc", "", "UTC exclusive cutoff (empty retains frozen offline cohort)")
	output := flags.String("output", "", "new private output directory")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !filepath.IsAbs(*activity) || !filepath.IsAbs(*manifest) || !filepath.IsAbs(*graph) || !filepath.IsAbs(*output) {
		fmt.Fprintln(stderr, "Port-offline requires absolute --activity-db, --manifest, --graph and --output")
		return 2
	}
	parent, err := os.Lstat(filepath.Dir(*output))
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0077 != 0 {
		fmt.Fprintln(stderr, "Port-offline requires an existing owner-only output parent")
		return 2
	}
	if _, err := os.Lstat(*output); !os.IsNotExist(err) {
		fmt.Fprintln(stderr, "Port-offline refuses an existing output")
		return 1
	}
	if err := os.Mkdir(*output, 0700); err != nil {
		fmt.Fprintln(stderr, "Unable to create private offline output")
		return 1
	}
	inputs := attributionparity.Inputs{ActivityDB: *activity, Manifest: *manifest, Graph: *graph, CohortStartUTC: *cohortStart, CutoffUTC: *cutoff}
	if err := attributionparity.Run(inputs, *output); err != nil {
		fmt.Fprintln(stderr, "Offline attribution preparation incomplete; private output retained for inspection")
		return 1
	}
	draft, err := os.ReadFile(filepath.Join(*output, "provider-input-draft-v4.json"))
	if err != nil {
		fmt.Fprintln(stderr, "Unable to read private provider draft")
		return 1
	}
	var payload any
	if err := json.Unmarshal(draft, &payload); err != nil {
		fmt.Fprintln(stderr, "Invalid private provider draft")
		return 1
	}
	wire, err := attributionparity.SerializeBatch([]byte(attributionprovider.BatchPreamble), payload)
	if err != nil {
		fmt.Fprintln(stderr, "Unable to serialize provider batch")
		return 1
	}
	if err := os.WriteFile(filepath.Join(*output, "provider-wire-stdin.txt"), wire, 0600); err != nil {
		fmt.Fprintln(stderr, "Unable to write private provider batch")
		return 1
	}
	var summary struct {
		Cases []json.RawMessage `json:"cases"`
	}
	if err := json.Unmarshal(draft, &summary); err != nil {
		fmt.Fprintln(stderr, "Unable to summarize private provider draft")
		return 1
	}
	fmt.Fprintf(stdout, "{\"state\":\"complete\",\"provider_cases\":%d,\"provider_calls\":0}\n", len(summary.Cases))
	return 0
}
