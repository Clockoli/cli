package clockoli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// Hermes evidence is a whole-snapshot, direct-user-only projection. The
// metadata stream supplies native timestamps; neither reader supplies turns.
type hermesReconcileContext struct {
	ID, Text         string
	TimestampMS      int64
	IndependentHuman bool
}

var errHermesReconcileLimit = errors.New("Hermes reconciliation limit")

func hermesTaskTerms(titles []string) []string {
	terms := make([]string, 0, 128)
	seen := map[string]bool{}
	for _, title := range titles {
		for _, word := range strings.FieldsFunc(title, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
			word = strings.ToLower(word)
			if len([]rune(word)) < 3 || len([]rune(word)) > 80 || seen[word] {
				continue
			}
			seen[word] = true
			terms = append(terms, word)
			if len(terms) == 128 {
				return terms
			}
		}
	}
	return terms
}

func readHermesReconcile(ctx context.Context, s *activitystore.Store, source ai.LocalActivitySource, sourceID string, cursor activitystore.CursorState, terms []string, curatedUsers map[int64]bool) ([]hermesReconcileContext, error) {
	read := func() ([]ai.LocalHermesDirectText, error) {
		if curatedUsers != nil {
			return ai.ReadLocalHermesDirectTextCurated(ctx, source.Path, curatedUsers, terms...)
		}
		return ai.ReadLocalHermesDirectText(ctx, source.Path, terms...)
	}
	text, err := read()
	if err != nil {
		return nil, fmt.Errorf("Hermes text unavailable: %w", err)
	}
	if len(text) > 8192 {
		return nil, errHermesReconcileLimit
	}
	byNative := make(map[int64]ai.LocalHermesDirectText, len(text))
	for _, row := range text {
		if row.ID <= 0 || byNative[row.ID].ID != 0 {
			return nil, errors.New("Hermes identity mismatch")
		}
		byNative[row.ID] = row
	}
	seen := make(map[int64]bool, len(text))
	seenCurated := make(map[int64]bool, len(curatedUsers))
	seenEvidence := make(map[string]bool)
	contexts := make([]hermesReconcileContext, 0)
	var info ai.LocalHermesSnapshotInfo
	err = ai.StreamLocalHermesSnapshotWithInfo(ctx, source.Path, func(v ai.LocalHermesSnapshotInfo) error { info = v; return nil }, func(rows []ai.LocalHermesRow) error {
		for _, r := range rows {
			if len(seen) >= 8192 || seen[r.ID] {
				return errHermesReconcileLimit
			}
			seen[r.ID] = true
			t, ok := byNative[r.ID]
			if !ok || t.SessionID != r.SessionID || t.MessageUID != r.MessageUID || r.Timestamp.IsZero() || r.Timestamp.UnixMilli() < 0 {
				return errors.New("Hermes projection mismatch")
			}
			if r.Role != "user" {
				continue
			}
			if curatedUsers[r.ID] {
				if t.Classification != "curated_direct" || !t.IndependentHuman {
					return errors.New("curated Hermes classification mismatch")
				}
				seenCurated[r.ID] = true
			}
			var id string
			if r.MessageUID != "" {
				id = s.ScopedID("observation", sourceID, "uid:"+r.MessageUID, "user", strconv.FormatInt(r.Timestamp.UnixMilli(), 10))
			} else {
				id = s.ScopedID("observation", sourceID, r.SessionID, "id:"+strconv.FormatInt(r.ID, 10))
			}
			if seenEvidence[id] {
				return errors.New("Hermes duplicate evidence")
			}
			seenEvidence[id] = true
			contexts = append(contexts, hermesReconcileContext{ID: id, Text: t.Snippet, TimestampMS: r.Timestamp.UnixMilli(), IndependentHuman: t.IndependentHuman})
		}
		return nil
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("Hermes metadata unavailable: %w", err)
	}
	if len(seen) != len(text) || len(seenCurated) != len(curatedUsers) || info.SourceSize != cursor.SourceSize || s.ScopedID("hermes-file", info.SourceIdentity) != cursor.SourceIdentity {
		return nil, errors.New("Hermes snapshot mismatch")
	}
	// A separate pinned read must agree with the text snapshot before any
	// publication. Collector cursor CAS is checked again by the index writer.
	again, err := read()
	if err != nil || len(again) != len(text) {
		return nil, errors.New("Hermes source changed")
	}
	for i := range text {
		if text[i] != again[i] {
			return nil, errors.New("Hermes source changed")
		}
	}
	return contexts, nil
}
