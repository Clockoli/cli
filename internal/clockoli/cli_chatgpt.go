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
	"github.com/Clockoli/cli/internal/chatgptimport"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type chatGPTImportReport struct {
	State         string `json:"state"`
	Files         int    `json:"files"`
	Conversations int    `json:"conversations"`
	activitystore.ChatGPTImportResult
	Diagnostics []string `json:"diagnostics,omitempty"`
}

func runImportChatGPT(args []string, out, diag io.Writer) int {
	f := flag.NewFlagSet("import-chatgpt", flag.ContinueOnError)
	f.SetOutput(diag)
	source := f.String("source", "", "conversations.json or unpacked export directory")
	account := f.String("account", "", "stable local account scope")
	db := f.String("db", "", "private ActivityStore database")
	dry := f.Bool("dry-run", false, "validate and report without writes")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || *source == "" || strings.TrimSpace(*account) == "" || len(*account) > 128 {
		fmt.Fprintln(diag, "invalid ChatGPT import arguments")
		return 2
	}
	files, err := chatgptimport.Files(*source)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	ctx := context.Background()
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
	report := chatGPTImportReport{State: "complete", Files: len(files)}
	drySeen := map[string]string{}
	for _, file := range files {
		err = chatgptimport.Read(file, func(c chatgptimport.Conversation) error {
			report.Conversations++
			var r activitystore.ChatGPTImportResult
			var e error
			if store != nil {
				r, e = store.ImportChatGPTConversation(ctx, *account, c, *dry)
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
					key := c.ID + "\x00" + m.NodeID + "\x00" + m.MessageID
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
	fmt.Fprintf(diag, "ChatGPT import: %s; %d conversations, %d added, %d updated, %d repeated, %d skipped, %d unsupported parts\n", report.State, report.Conversations, report.Added, report.Updated, report.Repeated, report.Skipped, report.Unsupported)
	if json.NewEncoder(out).Encode(report) != nil {
		return 1
	}
	if report.State == "partial" {
		return 1
	}
	return 0
}

func chatGPTEvents(ctx context.Context, store *activitystore.Store, account string, start, end time.Time) ([]d.Event, int, error) {
	rows, unknown, err := store.ChatGPTMessagesWindow(ctx, account, start.Add(-72*time.Hour).UnixMilli(), end.UnixMilli())
	if err != nil {
		return nil, 0, err
	}
	r := retrospective{store: store, contextLo: start.Add(-72 * time.Hour), start: start, end: end, cleanEvaluatedIDs: true}
	for _, m := range rows {
		if strings.TrimSpace(m.Text) == "" {
			continue
		}
		e := d.Event{Agent: "chatgpt", Root: m.Conversation, Session: m.Conversation, Evidence: m.Evidence, At: m.TimestampMS, Ordinal: m.Ordinal, Text: m.Text, Titles: []string{m.Title}}
		if err := r.add(ctx, e, false); err != nil {
			return nil, unknown, err
		}
	}
	return r.events, unknown, nil
}

func strategyChatGPTPass(ctx context.Context, store *activitystore.Store, transport clockolitime.TransportSnapshot, account, root, model string, runner ap.StructuredRunner, start, end time.Time) (strategyIncrementalSummary, int, []activitystore.ChatGPTLinkReport, error) {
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
	events, unknown, err := chatGPTEvents(ctx, store, account, start, end)
	if err != nil {
		return empty, unknown, nil, err
	}
	result, err := strategyExecuteIncremental(ctx, store, scope, model, root, runner, events, records, tasks, start, end, 2, 72*time.Hour)
	if err != nil {
		return result, unknown, nil, err
	}
	links, err := store.ChatGPTLinks(ctx, account, scope)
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
	f := flag.NewFlagSet("match-chatgpt", flag.ContinueOnError)
	f.SetOutput(diag)
	account := f.String("account", "", "import account scope")
	db := f.String("db", "", "existing private ActivityStore")
	from := f.String("from", "", "UTC first date")
	to := f.String("to", "", "UTC exclusive date")
	provider := f.String("provider", "", "codex")
	ack := f.Bool("ack-codex-read-only-risk", false, "authorize selected conversation transmission")
	if f.Parse(args) != nil || f.NArg() != 0 || *account == "" || *from == "" || *to == "" || *provider != "codex" || !*ack {
		fmt.Fprintln(diag, "match-chatgpt requires account, UTC period, --provider codex and explicit transmission acknowledgement")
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
	summary, unknown, links, err := strategyChatGPTPass(ctx, store, bridge, *account, root, model, runner, start, end)
	if err != nil {
		fmt.Fprintln(diag, "ChatGPT matching failed:", err)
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
