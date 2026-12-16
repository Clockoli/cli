package clockoli

import (
	"encoding/json"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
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
	return runAttributionPortOfflineScoped(args, stdout, stderr, false)
}

func runAttributionPortOfflineScoped(args []string, stdout, stderr io.Writer, automatic bool, history ...attributionparity.ContinuationContext) int {
	flags := flag.NewFlagSet("attribution port-offline", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	activity := flags.String("activity-db", "", "explicit local activity snapshot")
	manifest := flags.String("manifest", "", "explicit local task selection")
	graph := flags.String("graph", "", "explicit retrospective relationship graph")
	cohortStart := flags.String("cohort-start-utc", "", "UTC lower bound (empty retains frozen offline cohort)")
	cutoff := flags.String("cutoff-utc", "", "UTC exclusive cutoff (empty retains frozen offline cohort)")
	policy := flags.String("matching-policy", "", "versioned matching policy (internal)")
	output := flags.String("output", "", "new private output directory")
	contextual := len(history) == 1 && history[0].SegmentMode != ""
	if flags.Parse(args) != nil || flags.NArg() != 0 || *policy != "" && (!automatic && !contextual || *policy != attributionparity.GeneralLexicalPolicy) || !filepath.IsAbs(*activity) || !filepath.IsAbs(*manifest) || !filepath.IsAbs(*graph) || !filepath.IsAbs(*output) {
		fmt.Fprintln(stderr, "Port-offline requires absolute --activity-db, --manifest, --graph and --output")
		return 2
	}
	parent, err := os.Lstat(filepath.Dir(*output))
	if err != nil || !parent.IsDir() || privatefs.Perm(filepath.Dir(*output), parent)&0077 != 0 {
		fmt.Fprintln(stderr, "Port-offline requires an existing owner-only output parent")
		return 2
	}
	if _, err := os.Lstat(*output); !os.IsNotExist(err) {
		fmt.Fprintln(stderr, "Port-offline refuses an existing output")
		return 1
	}
	if err := privatefs.Mkdir(*output, 0700); err != nil {
		fmt.Fprintln(stderr, "Unable to create private offline output")
		return 1
	}
	inputs := attributionparity.Inputs{ActivityDB: *activity, Manifest: *manifest, Graph: *graph, CohortStartUTC: *cohortStart, CutoffUTC: *cutoff, Policy: *policy}
	if err := attributionparity.Run(inputs, *output, history...); err != nil {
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
	if *policy == attributionparity.GeneralLexicalPolicy {
		payload, err = generalProviderProjection(payload)
		if err != nil {
			fmt.Fprintln(stderr, "Unable to project bounded provider request")
			return 1
		}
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

// The sealed full draft remains private and contains canonical task identities
// for exact translation. Only model options and minimum display fields enter
// the inference wire. Reject malformed draft shapes rather than falling back
// to the unrestricted local payload.
func generalProviderProjection(raw any) (map[string]any, error) {
	payload, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("invalid general draft")
	}
	cases, ok := payload["cases"].([]any)
	if !ok {
		return nil, fmt.Errorf("invalid general cases")
	}
	offered := map[string]bool{}
	for _, item := range cases {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid general case")
		}
		options, ok := entry["task_options"].([]any)
		if !ok {
			return nil, fmt.Errorf("invalid general options")
		}
		for _, option := range options {
			id, ok := option.(string)
			if !ok || id == "" {
				return nil, fmt.Errorf("invalid general option")
			}
			offered[id] = true
		}
	}
	catalog, ok := payload["task_catalog"].([]any)
	if !ok {
		return nil, fmt.Errorf("invalid general catalog")
	}
	projected := []any{}
	seen := map[string]bool{}
	for _, item := range catalog {
		task, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid general task")
		}
		id, ok := task["id"].(string)
		if !ok || id == "" || seen[id] {
			return nil, fmt.Errorf("invalid general task identity")
		}
		seen[id] = true
		if offered[id] {
			title, ok := task["title"].(string)
			if !ok {
				return nil, fmt.Errorf("invalid general title")
			}
			projected = append(projected, map[string]any{"id": id, "title": attributionparity.GeneralProviderDisplayTitle(title)})
		}
	}
	for id := range offered {
		if !seen[id] {
			return nil, fmt.Errorf("general option absent from catalog")
		}
	}
	relationships, ok := payload["task_relationships"].([]any)
	if !ok {
		return nil, fmt.Errorf("invalid general relationships")
	}
	edges := []any{}
	for _, item := range relationships {
		edge, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid general relationship")
		}
		from, okFrom := edge["from_id"].(string)
		to, okTo := edge["to_id"].(string)
		if !okFrom || !okTo {
			return nil, fmt.Errorf("invalid general relationship endpoints")
		}
		if offered[from] && offered[to] {
			edges = append(edges, edge)
		}
	}
	return map[string]any{"version": payload["version"], "instruction": payload["instruction"], "cases": cases, "task_catalog": projected, "task_relationships": edges}, nil
}

// Batch v4 requires exactly five top-level fields. Only the new general
// projection has an id+title-only catalog; frozen parity always carries URL.
func generalProjectedCatalog(catalog json.RawMessage) bool {
	var tasks []map[string]json.RawMessage
	if json.Unmarshal(catalog, &tasks) != nil || len(tasks) == 0 {
		return false
	}
	for _, task := range tasks {
		if len(task) != 2 || task["id"] == nil || task["title"] == nil {
			return false
		}
	}
	return true
}
