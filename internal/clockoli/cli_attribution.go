package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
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
		var report activitystore.TimeReport
		report, err = store.TimeReport(ctx, lower, upper)
		if err == nil && *path == "" && *at == "" && attributionRunHasConsent() {
			if snapshot, e := latestCalendarSnapshot(); e == nil {
				latestTaskHuman(store, &report, snapshot, lower, upper)
			}
		}
		value = report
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

// Only reconcile's explicitly acknowledged Codex mode can invoke a provider.
// Read-only execution is not a credential or unrelated-file boundary.
func runAttribution(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, "Attribution requires a subcommand")
		return 2
	}
	if args[1] == "replay" {
		return runAttributionReplay(args[2:], stdout, stderr)
	}
	if args[1] == "run" {
		return runAttributionRun(args[2:], stdout, stderr)
	}
	if args[1] == "refresh-resources" {
		return runResourceRefresh(args[2:], stdout, stderr)
	}
	if args[1] == "input" {
		return runAttributionInput(args[2:], stdout, stderr)
	}
	if args[1] == "git-output" {
		return runAIPublication(args[2:], stdout, stderr)
	}
	if args[1] == "bridge" {
		return runBridgeSetup(args[2:], stderr)
	}
	if args[1] == "calendar" {
		return runAttributionCalendar(args[2:], stdout, stderr)
	}
	if args[1] == "background" {
		return runBackground(args[2:], stdout, stderr)
	}
	if args[1] == "sync" {
		return runAttributionSync(args[2:], stdout, stderr)
	}
	if args[1] == "init" {
		return runAttributionInit(args[2:], stdout, stderr)
	}
	if args[1] == "discover" {
		return runAttributionDiscover(args[2:], stdout, stderr)
	}
	if args[1] == "port-offline" {
		return runAttributionPortOffline(args[2:], stdout, stderr)
	}
	if args[1] == "port-prepare" {
		return runAttributionPortPrepare(args[2:], stdout, stderr)
	}
	if args[1] == "port-infer" {
		return runAttributionPortInfer(args[2:], stdout, stderr)
	}
	if args[1] == "reconcile" {
		return runAttributionReconcile(args[2:], stdout, stderr)
	}
	if args[1] == "preview" {
		return runAttributionPreview(args[2:], stdout, stderr)
	}
	if args[1] == "explain" {
		for _, arg := range args[2:] {
			if arg == "--destination" || strings.HasPrefix(arg, "--destination=") {
				return runAttributionPreview(args[2:], stdout, stderr)
			}
		}
	}
	if args[1] == "index" {
		return runAttributionIndex(args[2:], stdout, stderr)
	}
	if args[1] == "import" {
		return runAttributionImport(args[2:], stdout, stderr)
	}
	switch args[1] {
	case "pending", "proposals", "usage", "explain":
		return runAttributionRead(args[1], args[2:], os.Stdin, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "Unknown attribution command")
		return 2
	}
}

// Initialize only a fresh, explicitly named store in a private directory;
// unlike collect, this command never discovers or reads agent history.
func runAttributionInit(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("attribution init", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	db := f.String("db", "", "new private activity database")
	if f.Parse(args) != nil || f.NArg() != 0 || !filepath.IsAbs(*db) {
		fmt.Fprintln(stderr, "Init requires an absolute --db in a private directory")
		return 2
	}
	parent, err := os.Lstat(filepath.Dir(*db))
	if err != nil || !parent.IsDir() || privatefs.Perm(filepath.Dir(*db), parent)&0077 != 0 {
		fmt.Fprintln(stderr, "Init requires an existing owner-only directory")
		return 2
	}
	if _, err := os.Lstat(*db); !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stderr, "Init refuses to replace existing storage")
		return 1
	}
	store, err := activitystore.Open(context.Background(), attributionOptions(*db))
	if err != nil {
		fmt.Fprintln(stderr, "Unable to initialize private activity storage")
		return 1
	}
	if err := store.Close(); err != nil {
		fmt.Fprintln(stderr, "Unable to close private activity storage")
		return 1
	}
	return attributionResult(stdout, stderr, attributionReport{State: "initialized"}, 0)
}

func attributionOptions(db string) activitystore.Options {
	opts := activitystore.Options{DBPath: db}
	if db != "" {
		opts.ConfigDir = filepath.Dir(db)
	}
	return opts
}

type attributionReport struct {
	State             string   `json:"state"`
	Reason            string   `json:"reason,omitempty"`
	Histories         []string `json:"histories,omitempty"`
	InferenceProvider string   `json:"inference_provider,omitempty"`
	Indexed           int      `json:"indexed"`
	AtLimit           bool     `json:"at_limit,omitempty"`
	UsageTokens       int64    `json:"provider_usage_tokens,omitempty"`
}

func attributionResult(stdout, stderr io.Writer, report attributionReport, code int) int {
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "Unable to write attribution report")
		return 1
	}
	return code
}

func runAttributionIndex(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("attribution index", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	db := flags.String("db", "", "existing private activity database")
	harness := flags.String("harness", "", "codex or hermes")
	path := flags.String("source", "", "explicit local source file")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *path == "" || (*harness != "codex" && *harness != "hermes") {
		fmt.Fprintln(stderr, "Index requires --harness codex|hermes and --source PATH")
		return 2
	}
	// No catalog of validated task terms exists for Hermes snippets. Returning
	// partial is safer than guessing terms or publishing an empty 'complete' index.
	if *harness == "hermes" {
		return attributionResult(stdout, stderr, attributionReport{State: "unavailable", Reason: "task_catalog_required"}, 1)
	}
	ctx := context.Background()
	store, err := activitystore.OpenExistingWritable(ctx, attributionOptions(*db))
	if errors.Is(err, activitystore.ErrUninitialized) {
		return attributionResult(stdout, stderr, attributionReport{State: "unavailable", Reason: "uninitialized"}, 1)
	}
	if err != nil {
		fmt.Fprintln(stderr, "Unable to open local activity storage")
		return 1
	}
	defer store.Close() //nolint:errcheck
	canonical, err := filepath.EvalSymlinks(*path)
	if err != nil {
		return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "source_unavailable"}, 1)
	}
	source := ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: *path}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "source_identity"}, 1)
	}
	cursor, ok, err := store.Cursor(ctx, id)
	if err == nil && !ok && canonical != *path {
		// Discovery canonicalizes aliases, while explicit direct collection may
		// have used the original path. Resolve only when that source is absent.
		source.Path = canonical
		id, err = store.SourceID(source.Harness, source.Type, source.Path)
		if err == nil {
			cursor, ok, err = store.Cursor(ctx, id)
		}
	}
	if err != nil || !ok || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize {
		return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "collector_incomplete"}, 1)
	}
	// Read from zero to reconstruct lifecycle across page boundaries. The
	// accepted prefix is private until EOF and exact collector-cursor equality.
	var records []ai.CodexDirectUserRecord
	readCursor := ai.ClockoliJSONLCursor{}
	for {
		read, readErr := ai.ReadCodexDirectUserContext(ctx, source, readCursor)
		if read.Reset || read.Cursor == (ai.ClockoliJSONLCursor{}) && readErr != nil || len(records)+len(read.Records) > 10000 {
			return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "source_read_or_limit"}, 1)
		}
		records = append(records, read.Records...)
		if readErr != nil && !errors.Is(readErr, ai.ErrClockoliJSONLBudget) || read.Partial && readErr == nil {
			return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "source_read_or_limit"}, 1)
		}
		if !read.Partial && readErr == nil {
			readCursor = read.Cursor
			break
		}
		if read.Cursor == readCursor || read.Cursor.Offset <= readCursor.Offset {
			return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "source_read_or_limit"}, 1)
		}
		readCursor = read.Cursor
	}
	if readCursor.Offset != cursor.Offset || readCursor.SourceSize != cursor.SourceSize || readCursor.PrefixSHA256 != cursor.Fingerprint || readCursor.SourceID != cursor.SourceIdentity {
		return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "collector_cursor_mismatch"}, 1)
	}
	contexts := ai.CodexDirectUserContexts(id, records)
	if len(contexts) > 10000 {
		return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "index_limit"}, 1)
	}
	items := make([]activitystore.IndexedActivity, 0, len(contexts))
	for _, item := range contexts {
		// Offset identifies one source-owned native message; source and type
		// domain separation prevents cross-source or cross-entity collisions.
		items = append(items, activitystore.IndexedActivity{ID: store.ScopedID("attribution-codex-user", id, strconv.FormatInt(item.Offset, 10)), Text: item.Text})
	}
	if err := store.ReplaceIndexedActivities(ctx, id, cursor, items); err != nil {
		return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "index_conflict_or_invalid"}, 1)
	}
	return attributionResult(stdout, stderr, attributionReport{State: "complete", Indexed: len(items)}, 0)
}

func runAttributionRead(command string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("attribution "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	db := flags.String("db", "", "existing private activity database")
	queryStdin := flags.Bool("query-stdin", false, "read one private search term from standard input")
	if flags.Parse(args) != nil || flags.NArg() != 0 || (command != "pending" && *queryStdin) {
		fmt.Fprintln(stderr, "Invalid attribution read arguments")
		return 2
	}
	query := ""
	if *queryStdin {
		data, err := io.ReadAll(io.LimitReader(stdin, 259))
		if err != nil || len(data) > 258 {
			fmt.Fprintln(stderr, "Invalid private search input")
			return 2
		}
		query = strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		if query == "" || len(query) > 256 || strings.ContainsAny(query, "\r\n") {
			fmt.Fprintln(stderr, "Invalid private search input")
			return 2
		}
	}
	ctx := context.Background()
	store, err := activitystore.OpenExisting(ctx, attributionOptions(*db))
	if errors.Is(err, activitystore.ErrUninitialized) {
		state := "unavailable"
		if command == "usage" {
			state = "uninitialized"
		}
		return attributionResult(stdout, stderr, attributionReport{State: state, Reason: "uninitialized"}, 0)
	}
	if err != nil {
		fmt.Fprintln(stderr, "Unable to read local activity storage")
		return 1
	}
	defer store.Close() //nolint:errcheck
	if command == "usage" {
		total, err := store.AttributionUsageTotal(ctx)
		if err == nil {
			return attributionResult(stdout, stderr, attributionReport{State: "complete", UsageTokens: total}, 0)
		}
	} else if command == "pending" {
		var items []activitystore.IndexedActivity
		if query == "" {
			items, err = store.ListActivities(ctx, 100)
		} else {
			items, err = store.SearchActivities(ctx, query, 100)
		}
		if err == nil {
			return attributionResult(stdout, stderr, attributionReport{State: "partial", Reason: "assignments_unavailable", Indexed: len(items), AtLimit: len(items) == 100}, 0)
		}
	} else {
		// There is no automatic prediction workflow. A valid schema is not
		// proof that proposals or explanations have been generated.
		return attributionResult(stdout, stderr, attributionReport{State: "unavailable", Reason: "inference_disabled"}, 0)
	}
	fmt.Fprintln(stderr, "Unable to read attribution data")
	return 1
}
