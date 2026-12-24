package ai

import (
	"strconv"

	"github.com/Clockoli/cli/internal/activitysegment"
)

// CodexAttributionEvidence associates only native lifecycle events with the
// messages between them. The caller supplies the retained source prefix across
// cursor batches (including resumed sessions) and replaces it on a cursor
// reset. A suffix by itself cannot establish an active turn. SourceID is the
// caller's stable source identity, never a path. Neither prompts nor replies
// are copied into this metadata projection.
func CodexAttributionEvidence(sourceID string, records []LocalActivityRecord) []activitysegment.Event {
	events := make([]activitysegment.Event, 0, len(records))
	for _, r := range records {
		events = append(events, activitysegment.Event{SourceID: sourceID, SessionID: r.SessionID, ID: strconv.FormatInt(r.Offset, 10), Kind: r.Kind, Role: r.Role, TurnID: r.TurnID, At: r.Timestamp})
	}
	return activitysegment.Codex(events)
}

// HermesAttributionEvidence accepts native message headers and explicit
// provenance/continuation metadata from a trusted source audit. The existing
// message-page reader intentionally does not project content or display_kind;
// therefore rows without an independently verified provenance stay unresolved
// and must not enter an independent-human corpus. parentBySession and
// provenanceByID are keyed by native session/row IDs. A parented subagent is
// excluded even if its copied user row was marked direct.
func HermesAttributionEvidence(sourceID string, rows []LocalHermesRow, parentBySession, provenanceByID map[string]string) []activitysegment.HermesMessage {
	messages := make([]activitysegment.HermesMessage, 0, len(rows))
	for _, r := range rows {
		id := strconv.FormatInt(r.ID, 10)
		messages = append(messages, activitysegment.HermesMessage{SourceID: sourceID, ID: id, SessionID: r.SessionID, ParentSessionID: parentBySession[r.SessionID], Role: r.Role, MessageUID: r.MessageUID, Provenance: provenanceByID[id]})
	}
	return activitysegment.Hermes(messages)
}
