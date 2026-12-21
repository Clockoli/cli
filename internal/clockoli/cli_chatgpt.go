package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/chatexport"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type chatGPTImportReport struct {
	State         string `json:"state"`
	Format        string `json:"format"`
	Files         int    `json:"files"`
	Conversations int    `json:"conversations"`
	activitystore.ChatGPTImportResult
	Capabilities map[string]int `json:"capabilities"`
	Diagnostics  []string       `json:"diagnostics,omitempty"`
}

func runImportChatGPT(args []string, out, diag io.Writer) int {
	return runImportChats(append([]string{"--format", "chatgpt"}, args...), out, diag)
}

func runImportChats(args []string, out, diag io.Writer) int {
	return runImportChatsWith(args, out, diag, liveChatWorkflowDependencies())
}

func runImportChatsWith(args []string, out, diag io.Writer, deps chatWorkflowDependencies) int {
	f := flag.NewFlagSet("import-chats", flag.ContinueOnError)
	f.SetOutput(diag)
	source := f.String("source", "", "export JSON/HTML file or unpacked export directory")
	format := f.String("format", "", "chatgpt, claude or gemini when autodetection is ambiguous")
	account := f.String("account", "", "stable local account scope")
	db := f.String("db", "", "private ActivityStore database")
	dry := f.Bool("dry-run", false, "validate and report without writes")
	from := f.String("from", "", "UTC first date for matching")
	to := f.String("to", "", "UTC exclusive date for matching")
	provider := f.String("provider", "", "semantic provider for matching")
	ack := f.Bool("ack-codex-read-only-risk", false, "authorize conversation transmission")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || *source == "" || strings.TrimSpace(*account) == "" || len(*account) > 128 {
		fmt.Fprintln(diag, "invalid chat import arguments")
		return 2
	}
	withPeriod := *from != "" || *to != ""
	var start, end time.Time
	if withPeriod {
		var e1, e2 error
		start, e1 = time.Parse(time.DateOnly, *from)
		end, e2 = time.Parse(time.DateOnly, *to)
		if e1 != nil || e2 != nil || !start.Before(end) || *provider != "" && *provider != "codex" || !*dry && (*provider != "codex" || !*ack) {
			fmt.Fprintln(diag, "matching requires a valid UTC period, --provider codex and transmission acknowledgement")
			return 2
		}
		if !*dry && !chatCalendarDatabaseAllowed(*db) {
			fmt.Fprintln(diag, "a custom database requires an explicit isolated CLOCKOLI_BRIDGE_DIR for calendar publication")
			return 2
		}
	} else if *provider != "" || *ack {
		fmt.Fprintln(diag, "--provider and transmission acknowledgement require --from and --to")
		return 2
	}
	if *db != "" && !filepath.IsAbs(*db) {
		fmt.Fprintln(diag, "--db must be absolute")
		return 2
	}
	root := filepath.Dir(*db)
	if *db == "" {
		base, e := os.UserConfigDir()
		if e != nil {
			fmt.Fprintln(diag, "private configuration directory unavailable")
			return 1
		}
		root = filepath.Join(base, "clockoli", "activity")
	}
	ctx := context.Background()
	preparedSource, cleanup, err := chatexport.PrepareSource(ctx, *source, root, *dry)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	defer cleanup()
	selection, err := chatexport.Discover(preparedSource, *format)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	var store *activitystore.Store
	if *dry {
		store, err = activitystore.OpenExisting(ctx, attributionOptions(*db))
		if errors.Is(err, activitystore.ErrUninitialized) || errors.Is(err, activitystore.ErrUpgradeRequired) {
			err = nil
		}
	} else {
		store, err = activitystore.Open(ctx, attributionOptions(*db))
	}
	if err != nil {
		fmt.Fprintln(diag, "unable to open private ActivityStore:", err)
		return 1
	}
	if store != nil {
		defer store.Close()
	}
	report := chatGPTImportReport{State: "complete", Format: selection.Format, Files: len(selection.Files), Capabilities: map[string]int{}}
	var preview []chatPreviewConversation
	drySeen := map[string]string{}
	for _, file := range selection.Files {
		err = chatexport.Read(&selection, file, func(c chatexport.Conversation) error {
			if *dry && withPeriod {
				p := chatPreviewConversation{NativeID: c.ID, Title: c.Title, Skipped: c.Skipped != ""}
				for _, m := range c.Messages {
					if m.Role == "user" && m.TimeKnown && m.TimestampMS >= start.Add(-72*time.Hour).UnixMilli() && m.TimestampMS < end.UnixMilli() {
						p.Messages = append(p.Messages, m)
					}
				}
				preview = append(preview, p)
			}
			report.Conversations++
			cap := chatexport.Inspect(selection.Format, c)
			for key, present := range map[string]bool{"conversation_id": cap.ConversationID, "message_ids": cap.MessageIDs, "title": cap.Title, "roles": cap.Roles, "text": cap.Text, "time": cap.Time, "order": cap.Order, "branches": cap.Branches, "non_text": cap.NonText} {
				if present {
					report.Capabilities[key]++
				}
			}
			var r activitystore.ChatGPTImportResult
			var e error
			if store != nil {
				r, e = store.ImportChatConversation(ctx, selection.Format, *account, c, *dry)
			} else {
				if c.Skipped != "" {
					r.Skipped = 1
				} else {
					r.Added = len(c.Messages)
					r.Branches = c.Branches
					for _, m := range c.Messages {
						r.Unsupported += m.Unsupported
						if m.Role == "user" && !m.TimeKnown {
							r.UnknownTime++
						}
					}
				}
			}
			if e != nil {
				return e
			}
			if *dry && c.Skipped == "" {
				for _, m := range c.Messages {
					key := selection.Format + "\x00" + c.ID + "\x00" + m.NodeID + "\x00" + m.MessageID
					signature := fmt.Sprintf("%q:%q:%d:%t:%d:%t", m.Role, m.Text, m.TimestampMS, m.TimeKnown, m.Ordinal, m.Selected)
					if old, ok := drySeen[key]; ok {
						if r.Added > 0 {
							r.Added--
						} else if r.Updated > 0 {
							r.Updated--
						} else if r.Repeated > 0 {
							r.Repeated--
						}
						if old == signature {
							r.Repeated++
						} else {
							r.Updated++
						}
						r.Unsupported -= m.Unsupported
						if m.Role == "user" && !m.TimeKnown {
							r.UnknownTime--
						}
					}
					drySeen[key] = signature
				}
			}
			report.Added += r.Added
			report.Updated += r.Updated
			report.Repeated += r.Repeated
			report.Skipped += r.Skipped
			report.Unsupported += r.Unsupported
			report.UnknownTime += r.UnknownTime
			report.Branches += r.Branches
			if c.Skipped != "" {
				report.Diagnostics = append(report.Diagnostics, fmt.Sprintf("conversation %d: %s", report.Conversations, c.Skipped))
			}
			return nil
		})
		if err != nil {
			report.State = "partial"
			report.Diagnostics = append(report.Diagnostics, filepath.Base(file)+": "+err.Error())
			break
		}
	}
	if *dry && report.State == "complete" {
		report.State = "dry-run"
	}
	fmt.Fprintf(diag, "%s import: %s; %d conversations, %d added, %d updated, %d repeated, %d skipped, %d unsupported parts\n", selection.Format, report.State, report.Conversations, report.Added, report.Updated, report.Repeated, report.Skipped, report.Unsupported)
	if report.State == "partial" {
		_ = json.NewEncoder(out).Encode(report)
		return 1
	}
	if !withPeriod {
		if json.NewEncoder(out).Encode(report) != nil {
			return 1
		}
		return 0
	}
	result := chatWorkflowResult{State: "complete", Import: report}
	if *dry {
		result.State = "dry-run"
		bridge, bridgeErr := deps.snapshot()
		model, modelErr := deps.model()
		if modelErr != nil {
			model = "unavailable"
		}
		plan, e := previewChatClassification(ctx, store, selection, *account, preview, bridge, bridgeErr == nil, model, start, end)
		if e != nil {
			fmt.Fprintln(diag, "unable to prepare classification preview")
			return 1
		}
		if modelErr != nil {
			plan.State, plan.Reason = "limited", "model_configuration_unavailable"
		}
		result.Plan = &plan
		if json.NewEncoder(out).Encode(result) != nil {
			return 1
		}
		return 0
	}
	bridge, e := deps.snapshot()
	if e != nil {
		result.State, result.Reason = "partial", "authorized_catalog_unavailable"
		_ = json.NewEncoder(out).Encode(result)
		return 1
	}
	model, runner, e := deps.runner()
	if e != nil || runner == nil {
		result.State, result.Reason = "partial", "provider_unavailable"
		_ = json.NewEncoder(out).Encode(result)
		return 1
	}
	summary, unknown, links, e := strategyChatPass(ctx, store, bridge, selection.Format, *account, root, model, runner, start, end)
	result.Summary, result.UnknownTime, result.Links = &summary, unknown, links
	if e != nil {
		result.State, result.Reason = "partial", "matching_failed"
		_ = json.NewEncoder(out).Encode(result)
		return 1
	}
	count, limited, e := deps.publish(store, bridge)
	if e != nil {
		result.State, result.Reason = "partial", "calendar_unavailable"
		_ = json.NewEncoder(out).Encode(result)
		return 1
	}
	result.Calendar, result.CalendarTasks = "published", count
	if limited {
		result.Calendar = "partial_coverage"
	}
	if json.NewEncoder(out).Encode(result) != nil {
		return 1
	}
	return 0
}

func chatGPTEvents(ctx context.Context, store *activitystore.Store, account string, start, end time.Time) ([]d.Event, int, error) {
	return chatEvents(ctx, store, "chatgpt", account, start, end)
}

func chatEvents(ctx context.Context, store *activitystore.Store, format, account string, start, end time.Time) ([]d.Event, int, error) {
	rows, unknown, err := store.ChatMessagesWindow(ctx, format, account, start.Add(-72*time.Hour).UnixMilli(), end.UnixMilli())
	if err != nil {
		return nil, 0, err
	}
	r := retrospective{store: store, contextLo: start.Add(-72 * time.Hour), start: start, end: end, cleanEvaluatedIDs: true}
	for _, m := range rows {
		if strings.TrimSpace(m.Text) == "" {
			continue
		}
		e := d.Event{Agent: format, Root: m.Conversation, Session: m.Conversation, Evidence: m.Evidence, At: m.TimestampMS, Ordinal: m.Ordinal, Text: m.Text, Titles: []string{m.Title}}
		if err := r.add(ctx, e, false); err != nil {
			return nil, unknown, err
		}
	}
	return r.events, unknown, nil
}

func strategyChatGPTPass(ctx context.Context, store *activitystore.Store, transport clockolitime.TransportSnapshot, account, root, model string, runner ap.StructuredRunner, start, end time.Time) (strategyIncrementalSummary, int, []activitystore.ChatGPTLinkReport, error) {
	return strategyChatPass(ctx, store, transport, "chatgpt", account, root, model, runner, start, end)
}

func strategyChatPass(ctx context.Context, store *activitystore.Store, transport clockolitime.TransportSnapshot, format, account, root, model string, runner ap.StructuredRunner, start, end time.Time) (strategyIncrementalSummary, int, []activitystore.ChatGPTLinkReport, error) {
	var empty strategyIncrementalSummary
	flags, err := automaticSyncScopeForWindow(transport, activityWindow{Start: start, End: end})
	if err != nil {
		return empty, 0, nil, err
	}
	p := flags.prepare
	scope := store.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
	if err = store.ImportClockoliSnapshot(ctx, activitystore.TimeImportScope{Destination: p.Destination, StorageLogin: p.StorageLogin, ActorKind: p.ActorKind, ActorID: p.ActorID, CompleteIndexValidated: true}, transport.Snapshot); err != nil {
		return empty, 0, nil, err
	}
	graph, err := clockolitime.VerifiedRelationshipGraph(transport)
	if err != nil {
		return empty, 0, nil, err
	}
	sha := sha256.Sum256(graph)
	p.Graph, err = automaticPrivateInput(root, "graph-"+hex.EncodeToString(sha[:])+".json", graph)
	if err != nil {
		return empty, 0, nil, err
	}
	if err = runPreparationTasks(ctx, store, p, transport.Snapshot); err != nil {
		return empty, 0, nil, err
	}
	records, tasks, err := strategyIncrementalCatalog(store, scope, transport.Snapshot)
	if err != nil {
		return empty, 0, nil, err
	}
	formats := []string{format}
	if format == "all" {
		formats = chatexport.Names()
	}
	var events []d.Event
	var unknown int
	for _, name := range formats {
		one, missing, e := chatEvents(ctx, store, name, account, start, end)
		unknown += missing
		if e != nil {
			return empty, unknown, nil, e
		}
		events = append(events, one...)
	}
	result, err := strategyExecuteIncremental(ctx, store, scope, model, root, runner, events, records, tasks, start, end, 2, 72*time.Hour)
	if err != nil {
		return result, unknown, nil, err
	}
	var links []activitystore.ChatGPTLinkReport
	for _, name := range formats {
		one, e := store.ChatLinks(ctx, name, account, scope)
		if e != nil {
			return result, unknown, nil, e
		}
		links = append(links, one...)
	}
	if err == nil {
		titles := map[string]string{}
		for _, record := range transport.Snapshot.Records {
			titles[store.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)] = record.Title
		}
		for i := range links {
			links[i].Title = titles[links[i].Task]
		}
	}
	return result, unknown, links, err
}

func runMatchChatGPT(args []string, out, diag io.Writer) int {
	return runMatchChats(append([]string{"--format", "chatgpt"}, args...), out, diag)
}

func runMatchChats(args []string, out, diag io.Writer) int {
	f := flag.NewFlagSet("match-chats", flag.ContinueOnError)
	f.SetOutput(diag)
	format := f.String("format", "all", "all, chatgpt, claude or gemini")
	account := f.String("account", "", "import account scope")
	db := f.String("db", "", "existing private ActivityStore")
	from := f.String("from", "", "UTC first date")
	to := f.String("to", "", "UTC exclusive date")
	provider := f.String("provider", "", "codex")
	ack := f.Bool("ack-codex-read-only-risk", false, "authorize selected conversation transmission")
	if f.Parse(args) != nil || f.NArg() != 0 || *account == "" || *from == "" || *to == "" || *provider != "codex" || !*ack || *format != "all" && !chatexport.Has(*format) {
		fmt.Fprintln(diag, "match-chats requires account, UTC period, --provider codex and explicit transmission acknowledgement")
		return 2
	}
	if *db != "" && !filepath.IsAbs(*db) {
		fmt.Fprintln(diag, "--db must be absolute")
		return 2
	}
	start, e1 := time.Parse(time.DateOnly, *from)
	end, e2 := time.Parse(time.DateOnly, *to)
	if e1 != nil || e2 != nil || !start.Before(end) {
		fmt.Fprintln(diag, "invalid UTC period")
		return 2
	}
	root := filepath.Dir(*db)
	if *db == "" {
		base, e := os.UserConfigDir()
		if e != nil {
			return 1
		}
		root = filepath.Join(base, "clockoli", "activity")
	}
	ctx := context.Background()
	store, err := activitystore.OpenExistingWritable(ctx, attributionOptions(*db))
	if err != nil {
		fmt.Fprintln(diag, "unable to open ActivityStore:", err)
		return 1
	}
	defer store.Close()
	bridge, err := latestCalendarSnapshot()
	if err != nil {
		fmt.Fprintln(diag, "authorized local task catalog unavailable")
		return 1
	}
	model, runner, err := strategyBackgroundRunner()
	if err != nil || runner == nil {
		fmt.Fprintln(diag, "Codex provider unavailable")
		return 1
	}
	summary, unknown, links, err := strategyChatPass(ctx, store, bridge, *format, *account, root, model, runner, start, end)
	if err != nil {
		fmt.Fprintln(diag, "chat matching failed:", err)
		return 1
	}
	value := struct {
		State       string                            `json:"state"`
		Summary     strategyIncrementalSummary        `json:"summary"`
		UnknownTime int                               `json:"unknown_time"`
		Links       []activitystore.ChatGPTLinkReport `json:"links"`
	}{"complete", summary, unknown, links}
	if json.NewEncoder(out).Encode(value) != nil {
		return 1
	}
	return 0
}
