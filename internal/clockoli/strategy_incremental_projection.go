package clockoli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	d "github.com/Clockoli/cli/internal/strategyd"
)

// strategyIncrementalEvents joins a bounded native projection to observations
// already verified by the ordinary collector. It does not create an alternate
// source identity or accept unmatched user text for inference. Hermes requires
// its separate compression and steering reconstruction before admission.
func strategyIncrementalEvents(ctx context.Context, store *activitystore.Store, extracted attributionsource.Extraction, inventory map[string]attributionsource.Entry, asOf time.Time) ([]d.Event, error) {
	bySource := make(map[string]attributionsource.ExtractedSource, len(extracted.Sources))
	for _, source := range extracted.Sources {
		if _, ok := bySource[source.ID]; ok {
			return nil, errors.New("duplicate projected source")
		}
		bySource[source.ID] = source
	}
	r := retrospective{store: store, start: time.Unix(0, 0), end: asOf, cleanEvaluatedIDs: true}
	for _, seg := range extracted.Segments {
		entry, ok := inventory[seg.SourceID]
		source, exists := bySource[seg.SourceID]
		if !ok || !exists || entry.Agent != seg.Agent || seg.Inherited {
			if !ok || !exists || entry.Agent != seg.Agent {
				return nil, errors.New("native segment source mismatch")
			}
			continue
		}
		if seg.Agent == "hermes" {
			return nil, errors.New("Hermes compression and steering projection required")
		}
		stamp, err := time.Parse("2006-01-02T15:04:05.000Z", seg.Timestamp)
		if err != nil || !stamp.Before(asOf) {
			return nil, errors.New("invalid native segment time")
		}
		typ := "jsonl"
		if seg.Agent == "opencode" {
			typ = "sqlite"
		}
		storedSource, err := store.SourceID(seg.Agent, typ, entry.SourcePath)
		if err != nil {
			return nil, err
		}
		var evidence string
		switch seg.Agent {
		case "codex", "claude":
			if seg.Offset < 0 {
				return nil, errors.New("native JSONL offset unavailable")
			}
			evidence = store.ScopedID("observation", storedSource, strconv.FormatInt(seg.Offset, 10), "message", "user")
		case "opencode":
			locator, ok := strings.CutPrefix(seg.Locator, "message:")
			last := strings.LastIndexByte(locator, ':')
			if !ok || last < 1 || entry.NativeSessionID == "" {
				return nil, errors.New("invalid OpenCode native locator")
			}
			key := store.ScopedID("opencode-message", storedSource, entry.NativeSessionID, locator[:last])
			evidence = store.ScopedID("observation", storedSource, key)
		default:
			return nil, errors.New("unsupported native agent")
		}
		root := entry.NativeSessionID
		if root == "" {
			return nil, errors.New("native logical session unavailable")
		}
		e := d.Event{Agent: seg.Agent, Root: root, Session: root, Evidence: evidence, At: stamp.UnixMilli(), Text: seg.NativeText, Titles: nil}
		if source.Title != "" {
			e.Titles = []string{source.Title}
		}
		if err := r.add(ctx, e, false); err != nil {
			return nil, fmt.Errorf("native observation join: %w", err)
		}
	}
	return r.events, nil
}
