package clockoli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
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
func strategyIncrementalEvents(ctx context.Context, store *activitystore.Store, extracted attributionsource.Extraction, inventory map[string]attributionsource.Entry, windowStart, asOf time.Time, collection ...time.Time) ([]d.Event, error) {
	if !windowStart.Before(asOf) {
		return nil, errors.New("invalid incremental projection window")
	}
	bySource := make(map[string]attributionsource.ExtractedSource, len(extracted.Sources))
	for _, source := range extracted.Sources {
		if _, ok := bySource[source.ID]; ok {
			return nil, errors.New("duplicate projected source")
		}
		bySource[source.ID] = source
	}
	contextStart := windowStart.Add(-72 * time.Hour)
	r := retrospective{store: store, contextLo: contextStart, start: windowStart, end: asOf, cleanEvaluatedIDs: true}
	if len(collection) != 0 {
		r.committedProjection, r.collectionStart = true, collection[0]
	}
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
			return nil, errors.New("Hermes projection must use selected native sessions")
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
			if seg.Offset < 0 || entry.Prefix != nil && seg.Offset >= entry.Prefix.Offset() {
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
		if entry.Prefix != nil {
			root = source.NativeSessionID
		}
		if root == "" {
			return nil, errors.New("native logical session unavailable")
		}
		e := d.Event{Agent: seg.Agent, Root: root, Session: root, Evidence: evidence, Source: storedSource, At: stamp.UnixMilli(), Text: seg.NativeText, Excluded: seg.Excluded, Titles: nil}
		if seg.Agent == "codex" || seg.Agent == "claude" {
			// The verified JSONL byte offset is stable across appends and preserves
			// native order when several instructions share one timestamp.
			e.Ordinal = seg.Offset
		}
		if source.Title != "" {
			e.Titles = []string{source.Title}
		}
		if err := r.add(ctx, e, false); err != nil {
			return nil, fmt.Errorf("native observation join: %w", err)
		}
	}
	// The frozen Hermes reconstruction needs assistant/tool anchors to prove
	// compression copies. Read only selected sessions and their native ancestors
	// in one SQLite read transaction; no unrelated message body is projected.
	hermes := map[string][]string{}
	for _, entry := range inventory {
		if entry.Agent != "hermes" {
			continue
		}
		if entry.SourcePath == "" || entry.NativeSessionID == "" {
			return nil, errors.New("invalid selected Hermes source")
		}
		hermes[entry.SourcePath] = append(hermes[entry.SourcePath], entry.NativeSessionID)
	}
	for path, ids := range hermes {
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro"}
		db, err := sql.Open("sqlite", u.String())
		if err != nil {
			return nil, err
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			db.Close()
			return nil, err
		}
		h, closeHistory, err := historyFile(path)
		if err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
		turns, err := d.HermesSelected(ctx, tx, h, float64(contextStart.Unix()), float64(windowStart.Unix()), float64(asOf.Unix()), ids)
		closeHistory()
		if err == nil {
			err = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
		if closeErr := db.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, err
		}
		storedSource, err := store.SourceID("hermes", "sqlite", path)
		if err != nil {
			return nil, err
		}
		for _, turn := range turns {
			turn.Source = storedSource
			turn.Evidence = store.ScopedID("observation", storedSource, turn.Session, "id:"+strconv.FormatInt(turn.Ordinal, 10))
			if turn.UID != "" {
				turn.Evidence = store.ScopedID("observation", storedSource, "uid:"+turn.UID, "user", strconv.FormatInt(turn.At, 10))
			}
			if err := r.add(ctx, turn.Event, turn.Steer); err != nil {
				return nil, fmt.Errorf("Hermes native observation join: %w", err)
			}
		}
	}
	return r.events, nil
}
