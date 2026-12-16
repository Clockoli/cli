package clockoli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/attributioncorpus"
	"github.com/Clockoli/cli/internal/attributionnative"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionsource"
)

// All three Python stages must observe one sealed Hermes state. A live WAL
// database cannot be pinned by hashing only its main file. This is a safety
// gate, not an activity-selection rule or a change to the translated pipeline.
func sealedHermesDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("sealed Hermes snapshot must be a regular file")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
			return "", fmt.Errorf("sealed Hermes snapshot has a sidecar")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
			return "", fmt.Errorf("sealed Hermes snapshot changed during read")
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// The original Python experiment has one explicit source inventory, identity
// key, alias key and task cohort. The port keeps those inputs explicit: it
// neither invents another selection rule nor reads the production time store.
func runAttributionPortPrepare(args []string, stdout, stderr io.Writer) int {
	return runAttributionPortPrepareScoped(args, stdout, stderr, false)
}

func runAttributionPortPrepareScoped(args []string, stdout, stderr io.Writer, automatic bool, history ...attributionparity.ContinuationContext) int {
	flags := flag.NewFlagSet("attribution port-prepare", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	sourceMap := flags.String("source-map", "", "local selected source map")
	idKey := flags.String("identity-key", "", "existing source identity key")
	aliasKey := flags.String("alias-key", "", "existing private event alias key")
	state := flags.String("hermes-state", "", "read-only native Hermes state")
	manifest := flags.String("manifest", "", "task cohort")
	graph := flags.String("graph", "", "retrospective relationships")
	cohortStart := flags.String("cohort-start-utc", "", "UTC lower bound for retrieval")
	mode := flags.String("experimental-context", "", "offline only: past or historical")
	policy := flags.String("matching-policy", "", "versioned matching policy (internal)")
	cutoff := flags.String("cutoff-utc", "", "UTC exclusive upper bound for source and retrieval")
	output := flags.String("output", "", "new private output directory")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *policy != "" && (!automatic || *policy != attributionparity.GeneralLexicalPolicy) {
		fmt.Fprintln(stderr, "Invalid port-prepare arguments")
		return 2
	}
	for _, path := range []string{*sourceMap, *idKey, *aliasKey, *manifest, *graph, *output} {
		if !filepath.IsAbs(path) {
			fmt.Fprintln(stderr, "Port-prepare requires absolute private input and output paths")
			return 2
		}
	}
	if *state != "" && !filepath.IsAbs(*state) {
		fmt.Fprintln(stderr, "Port-prepare requires absolute Hermes state")
		return 2
	}
	parent, err := os.Lstat(filepath.Dir(*output))
	if err != nil || !parent.IsDir() || privatefs.Perm(filepath.Dir(*output), parent)&0077 != 0 {
		fmt.Fprintln(stderr, "Port-prepare requires an existing owner-only output parent")
		return 2
	}
	if _, err := os.Lstat(*output); !os.IsNotExist(err) {
		fmt.Fprintln(stderr, "Port-prepare refuses an existing output")
		return 1
	}
	raw, err := os.ReadFile(*sourceMap)
	if err != nil || len(raw) > 1<<20 {
		fmt.Fprintln(stderr, "Port-prepare source map unavailable")
		return 2
	}
	var selected map[string]attributionsource.Entry
	if json.Unmarshal(raw, &selected) != nil || len(selected) == 0 {
		fmt.Fprintln(stderr, "Port-prepare source map invalid")
		return 2
	}
	if *mode != "" {
		if *mode != "past" && *mode != "historical" {
			fmt.Fprintln(stderr, "Invalid experimental context")
			return 2
		}
		if len(history) == 0 {
			history = []attributionparity.ContinuationContext{{}}
		}
		history[0].SegmentMode = *mode
		history[0].DesktopFolders = map[string]string{}
		for id, entry := range selected {
			if entry.Agent == "codex" {
				if name := attributionparity.DesktopContainer(entry.SourcePath, entry.NativeSessionID); name != "" {
					history[0].DesktopFolders[id] = name
				}
			}
		}
		*policy = attributionparity.GeneralLexicalPolicy
	}
	needsHermes := false
	for _, entry := range selected {
		needsHermes = needsHermes || entry.Agent == "hermes"
	}
	if needsHermes && *state == "" {
		fmt.Fprintln(stderr, "Port-prepare selected Hermes state mismatch")
		return 2
	}
	live := false
	for _, entry := range selected {
		if entry.Agent == "hermes" && entry.SourcePath != "" && automatic && *policy == attributionparity.GeneralLexicalPolicy {
			live = true
		}
	}
	initial := ""
	if *state != "" && !live {
		initial, err = sealedHermesDigest(*state)
		if err != nil {
			fmt.Fprintln(stderr, "Port-prepare requires a sealed Hermes snapshot without SQLite sidecars")
			return 2
		}
	}
	checkSnapshot := func() bool {
		if live || *state == "" {
			return true
		}
		current, err := sealedHermesDigest(*state)
		return err == nil && current == initial
	}
	if err := privatefs.Mkdir(*output, 0700); err != nil {
		fmt.Fprintln(stderr, "Unable to create private port output")
		return 1
	}
	ctx := context.Background()
	index := filepath.Join(*output, "index.sqlite")
	buildattributionsource := attributionsource.BuildSealed
	if live {
		buildattributionsource = attributionsource.Build
	}
	if _, err := buildattributionsource(ctx, attributionsource.Config{HermesLive: live,
		SourceMap: *sourceMap, IdentityKey: *idKey, HermesState: *state,
		Output: index, TitlesOutput: filepath.Join(*output, "titles.sqlite"), CohortStartUTC: *cohortStart, CutoffUTC: *cutoff,
	}); err != nil {
		fmt.Fprintln(stderr, "Offline source index incomplete; private output retained")
		return 1
	}
	if !checkSnapshot() {
		fmt.Fprintln(stderr, "Sealed Hermes snapshot changed during source indexing; private output retained")
		return 1
	}
	corpus := filepath.Join(*output, "segments.sqlite")
	buildattributioncorpus := attributioncorpus.BuildSealed
	if live {
		buildattributioncorpus = attributioncorpus.Build
	}
	var actions map[string]string
	if automatic && len(history) == 1 && history[0].ConfirmRun != nil {
		actions = history[0].Actions
	}
	if _, err := buildattributioncorpus(ctx, attributioncorpus.Config{HermesLive: live, Actions: actions,
		SourceIndex: index, Inventory: *sourceMap, HermesState: *state,
		IdentityKey: *idKey, AliasKey: *aliasKey, Output: corpus, CohortStartUTC: *cohortStart, CutoffUTC: *cutoff,
	}); err != nil {
		fmt.Fprintln(stderr, "Offline corpus incomplete; private output retained")
		return 1
	}
	if !checkSnapshot() {
		fmt.Fprintln(stderr, "Sealed Hermes snapshot changed during corpus preparation; private output retained")
		return 1
	}
	activity := filepath.Join(*output, "activity.sqlite")
	buildattributionnative := attributionnative.BuildSealed
	if live {
		buildattributionnative = attributionnative.Build
	}
	if native, err := buildattributionnative(ctx, attributionnative.Config{HermesLive: live,
		Corpus: corpus, SourceIndex: index, Inventory: *sourceMap,
		HermesState: *state, IdentityKey: *idKey, AliasKey: *aliasKey, Output: activity, CohortStartUTC: *cohortStart, CutoffUTC: *cutoff,
	}); err != nil || *policy == attributionparity.GeneralLexicalPolicy && native.Counts["codex_snapshot_hash_mismatch"] > 0 {
		fmt.Fprintln(stderr, "Offline native activity incomplete; private output retained")
		return 1
	}
	if !checkSnapshot() {
		fmt.Fprintln(stderr, "Sealed Hermes snapshot changed during native activity preparation; private output retained")
		return 1
	}
	// An empty eligible cohort is a verified native result, not a retrieval
	// failure. The caller still checks every selected index row and collected
	// cursor before treating this as completion.
	if *cohortStart != "" && *cutoff != "" {
		start, startErr := time.Parse(time.RFC3339Nano, *cohortStart)
		end, endErr := time.Parse(time.RFC3339Nano, *cutoff)
		if startErr != nil || endErr != nil || !start.Before(end) {
			fmt.Fprintln(stderr, "Invalid native activity cohort")
			return 1
		}
		db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: sqliteURIPath(activity), RawQuery: "mode=ro"}).String())
		if err != nil {
			return 1
		}
		var eligible int
		err = db.QueryRowContext(ctx, `SELECT count(*) FROM activities WHERE utc>=? AND utc<?`, start.UTC().Format("2006-01-02T15:04:05.000Z"), end.UTC().Format("2006-01-02T15:04:05.000Z")).Scan(&eligible)
		if closeErr := db.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			fmt.Fprintln(stderr, "Native activity verification incomplete")
			return 1
		}
		if eligible == 0 {
			if !automatic {
				fmt.Fprintln(stderr, "No eligible native activity; no provider wire prepared")
				return 1
			}
			fmt.Fprintln(stdout, `{"state":"no_eligible_activity","provider_cases":0,"provider_calls":0}`)
			return 0
		}
	}
	// This reuses the single tested request writer; it invokes no model.
	return runAttributionPortOfflineScoped([]string{
		"--matching-policy", *policy,
		"--activity-db", activity, "--manifest", *manifest,
		"--graph", *graph, "--output", filepath.Join(*output, "batch"),
		"--cohort-start-utc", *cohortStart, "--cutoff-utc", *cutoff,
	}, stdout, stderr, automatic, history...)
}
