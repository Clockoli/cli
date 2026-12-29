package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributioncorpus"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/chatexport"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type chatWorkflowDependencies struct {
	snapshot func() (clockolitime.TransportSnapshot, error)
	model    func() (string, error)
	runner   func() (string, ap.StructuredRunner, error)
	publish  func(*activitystore.Store, clockolitime.TransportSnapshot) (int, bool, error)
}

func liveChatWorkflowDependencies() chatWorkflowDependencies {
	return chatWorkflowDependencies{
		snapshot: latestCalendarSnapshot,
		model:    automaticCodexModel,
		runner:   strategyBackgroundRunner,
		publish:  publishChatCalendar,
	}
}

type chatPreviewConversation struct {
	NativeID string
	Title    string
	Skipped  bool
	Messages []chatexport.Message
}

type chatClassificationPlan struct {
	State          string `json:"state"`
	Reason         string `json:"reason,omitempty"`
	Eligible       int    `json:"eligible_instructions"`
	New            int    `json:"new"`
	Reviewed       int    `json:"reviewed"`
	Reused         int    `json:"reused"`
	Deferred       int    `json:"deferred"`
	Cases          int    `json:"cases"`
	PlannedBatches int    `json:"planned_batches"`
	CandidateTasks int    `json:"candidate_tasks"`
	Withheld       int    `json:"withheld"`
	ProviderCalls  int    `json:"provider_calls"`
}

type chatWorkflowResult struct {
	State         string                            `json:"state"`
	Reason        string                            `json:"reason,omitempty"`
	Import        chatGPTImportReport               `json:"import"`
	Plan          *chatClassificationPlan           `json:"plan,omitempty"`
	Summary       *strategyIncrementalSummary       `json:"summary,omitempty"`
	UnknownTime   int                               `json:"unknown_time"`
	Links         []activitystore.ChatGPTLinkReport `json:"links,omitempty"`
	Calendar      string                            `json:"calendar,omitempty"`
	CalendarTasks int                               `json:"calendar_tasks,omitempty"`
}

func chatPreviewEvent(format, root, evidence, title string, m chatexport.Message) (d.Event, bool) {
	if !m.Selected || m.Role != "user" || !m.TimeKnown || strings.TrimSpace(m.Text) == "" {
		return d.Event{}, false
	}
	e := d.Event{Agent: format, Root: root, Session: root, Evidence: evidence, At: m.TimestampMS, Ordinal: m.Ordinal, Text: m.Text, Titles: []string{title}}
	clean, err := attributioncorpus.ProjectInstruction(e.Text)
	if err != nil || !utf8.ValidString(clean) {
		e.Text, e.Unsafe = "[local sanitization failed]", true
		return e, true
	}
	if clean == "" {
		return d.Event{}, false
	}
	e.Text = d.Clean(d.Normalize(clean, format, ""))
	return e, true
}

func chatPreviewRecords(snapshot clockolitime.AttributionSnapshot) []d.Record {
	records := make([]d.Record, 0, len(snapshot.Records))
	for _, t := range snapshot.Records {
		key := runPreparationTaskAlias(t.TaskKind + "\x00" + t.TaskID)
		if t.URL != "" {
			key = runPreparationTaskAlias(t.URL)
		}
		records = append(records, d.Record{Key: key, Title: t.Title, Description: t.WorkDescription, Start: t.StartUTC.UnixMilli(), End: t.EndUTC.UnixMilli(), Known: t.KnownMS, Open: t.IsRunning()})
	}
	return records
}

// previewChatClassification uses the same case selection and packet builder as
// live matching. Imported messages are overlaid in memory, including a changed
// selected branch. No source, decision, receipt or calendar file is written.
func previewChatClassification(ctx context.Context, store *activitystore.Store, selection chatexport.Selection, account string, incoming []chatPreviewConversation, transport clockolitime.TransportSnapshot, bridgeAvailable bool, model string, start, end time.Time) (chatClassificationPlan, error) {
	result := chatClassificationPlan{State: "ready"}
	events := map[string]d.Event{}
	if store != nil {
		prior, _, err := chatEvents(ctx, store, selection.Format, account, start, end)
		if err != nil {
			return result, err
		}
		for _, e := range prior {
			events[e.Evidence] = e
		}
	}
	contextLo := start.Add(-72 * time.Hour).UnixMilli()
	for _, c := range incoming {
		if c.Skipped {
			continue
		}
		root := selection.Format + "\x00" + account + "\x00" + c.NativeID
		if store != nil {
			root, _ = store.ChatExportEvidence(selection.Format, account, c.NativeID, chatexport.Message{})
		}
		for id, old := range events {
			if old.Root == root {
				delete(events, id)
			}
		}
		for _, m := range c.Messages {
			if m.TimestampMS < contextLo || m.TimestampMS >= end.UnixMilli() {
				continue
			}
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(root+"\x00"+m.NodeID+"\x00"+m.MessageID)))
			if store != nil {
				_, id = store.ChatExportEvidence(selection.Format, account, c.NativeID, m)
			}
			if e, ok := chatPreviewEvent(selection.Format, root, id, c.Title, m); ok {
				events[id] = e
			}
		}
	}
	ordered := make([]d.Event, 0, len(events))
	for _, e := range events {
		ordered = append(ordered, e)
		if e.At >= start.UnixMilli() && e.At < end.UnixMilli() {
			result.Eligible++
		}
	}
	if !bridgeAvailable {
		result.State, result.Reason = "limited", "authorized_catalog_unavailable"
		return result, nil
	}
	records := chatPreviewRecords(transport.Snapshot)
	point, err := d.PrepareChronological(nil, records, start.UnixMilli(), end.UnixMilli(), end.UnixMilli())
	if err != nil {
		return result, err
	}
	result.CandidateTasks = len(point.Keys)
	selected := map[string]bool{}
	var reviewAnchor map[string]d.Event
	if store != nil {
		flags, err := automaticSyncScopeForWindow(transport, activityWindow{Start: start, End: end})
		if err != nil {
			return result, err
		}
		p := flags.prepare
		scope := store.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
		_, taskIDs, err := strategyIncrementalCatalog(store, scope, transport.Snapshot)
		if err != nil {
			return result, err
		}
		caseSelection, err := strategySelectCases(ctx, store, scope, model, ordered, records, taskIDs, start.UnixMilli(), end.UnixMilli(), 2, (72 * time.Hour).Milliseconds())
		if err != nil {
			return result, err
		}
		selected, reviewAnchor = caseSelection.Selected, caseSelection.ReviewAnchor
		result.New, result.Reviewed, result.Reused, result.Deferred = caseSelection.New, caseSelection.Reviewed, caseSelection.Reused, caseSelection.Deferred
	} else {
		for _, e := range ordered {
			if e.At >= start.UnixMilli() && e.At < end.UnixMilli() {
				selected[e.Evidence] = true
			}
		}
		result.New = len(selected)
		result.State, result.Reason = "estimated", "activity_store_not_initialized"
	}
	if len(selected) == 0 {
		return result, nil
	}
	plan, err := d.PrepareIncremental(ordered, records, selected, start.UnixMilli(), end.UnixMilli(), 2, reviewAnchor)
	if err != nil {
		return result, err
	}
	plan, err = plan.IsolateUnsafe()
	if err != nil {
		return result, err
	}
	result.Cases, result.PlannedBatches, result.Withheld = len(plan.Events), len(plan.Packets), len(plan.Withheld)
	return result, nil
}

func publishChatCalendar(store *activitystore.Store, transport clockolitime.TransportSnapshot) (int, bool, error) {
	calendar, err := calendarProjection(store, transport, time.Now())
	if err != nil {
		return 0, false, err
	}
	calendar, limited := bridgeCalendarV1(calendar)
	data, err := json.Marshal(calendar)
	if err != nil {
		return 0, limited, err
	}
	return len(calendar.Tasks), limited, clockolitime.WriteCalendar(transport, data)
}

func chatCalendarDatabaseAllowed(db string) bool {
	if db == "" {
		return true
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return false
	}
	if filepath.Clean(db) == filepath.Join(base, "clockoli", "activity", "activity.sqlite") {
		return true
	}
	bridge := os.Getenv("CLOCKOLI_BRIDGE_DIR")
	return bridge != "" && filepath.Clean(bridge) != filepath.Join(base, "clockoli", "bridge")
}
