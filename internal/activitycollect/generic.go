package activitycollect

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/activitysegment"
	store "github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// Only aggregate counts are serializable. Requests are reconstructed on
// explicit review from the exact verified source, never stored in cleartext.
type GenericProof struct {
	Path       string
	Cursor     store.CursorState
	Dependency string
}
type GenericStats struct {
	Proofs                                                                           map[string]GenericProof `json:"-"`
	IndexTime                                                                        time.Duration           `json:"-"`
	Sources, Unchanged, Appends, Replacements, Decoded, Observations, Usage, Indexed int
	Origins                                                                          map[string]int
	HashedBytes                                                                      int64
}
type GenericRequest struct {
	ID, Source, Session, Turn, Agent, Repository, Body, Previous string
	Start, End                                                   time.Time
	Cursor                                                       store.CursorState
}

func (GenericRequest) MarshalJSON() ([]byte, error) { return nil, errors.New("private request") }
func proof(s *store.Store, id string, c store.CursorState, g ai.GenericSource) string {
	return s.ScopedID("generic-proof-v1", id, g.Dependency(), c.SourceIdentity, c.Fingerprint, strconv.FormatInt(c.Offset, 10), strconv.FormatInt(c.Generation, 10))
}
func genericBatch(ctx context.Context, s *store.Store, src ai.GenericSource, id string, read ai.GenericRead, previous store.CursorState, exists bool) (store.Batch, []GenericRequest, error) {
	name, format, _ := src.Location()
	cur := read.Cursor
	c := store.CursorState{Generation: previous.Generation + 1, Offset: cur.Offset, Fingerprint: cur.PrefixSHA256, SourceSize: cur.SourceSize, SourceIdentity: cur.SourceID, Status: "complete"}
	if read.Appended {
		c.Generation = previous.Generation
	}
	b := store.Batch{Source: store.Source{ID: id, Harness: name, Type: format, CursorState: c}, Outcome: store.ScanOutcome{Status: "complete"}, Replace: exists && !read.Appended}
	if exists {
		b.Expected = &previous
	}
	sessions := map[string]bool{}
	seen := map[string]bool{}
	var requests []GenericRequest
	var active store.Turn
	if read.Appended {
		t, e := s.OpenWireTurn(ctx, id, previous)
		if e != nil {
			return b, nil, e
		}
		active = t
	}
	closeTurn := func(status string, ms int64) {
		if active.ID == "" {
			return
		}
		active.Status = status
		if status == "completed" && active.StartedMS != nil && ms > *active.StartedMS {
			active.EndedMS = &ms
		} else if status == "completed" {
			active.Status = "incomplete"
		}
		b.Turns = append(b.Turns, active)
		active = store.Turn{}
	}
	var owner, previousInput string
	for _, r := range read.Events {
		sid := s.ScopedID("generic-session", name, src.Repository(), r.Session)
		if active.ID != "" && active.SessionID != sid {
			return b, nil, store.ErrConflict
		}
		if !sessions[sid] {
			b.Sessions = append(b.Sessions, store.Session{ID: sid})
			sessions[sid] = true
		}
		key := r.NativeKey()
		oid := s.ScopedID("generic-observation", id, sid, key)
		if key == "" || seen[oid] {
			return b, nil, store.ErrConflict
		}
		seen[oid] = true
		if read.Appended && r.ID != "" {
			if _, found, e := s.ReconciliationObservationByID(ctx, oid); e != nil || found {
				return b, nil, store.ErrConflict
			}
		}
		var ms int64
		if !r.At.IsZero() {
			ms = r.At.UnixMilli()
		}
		if r.Begin {
			overlap := active.ID != ""
			closeTurn("aborted", 0)
			if !overlap && ms > 0 {
				active = store.Turn{ID: s.ScopedID("generic-turn", sid, oid), SessionID: sid, StartedMS: &ms, Status: "active"}
			}
		}
		if r.Interrupted {
			closeTurn("aborted", 0)
		}
		ob := store.Observation{ID: oid, SessionID: sid, TurnID: active.ID, Kind: "other", TimestampMS: ms, NodeID: s.ScopedID("generic-origin", r.Facts["human"], r.Parent)}
		if r.Begin {
			ob.Kind = "turn_start"
		}
		if r.Finish {
			ob.Kind = "turn_end"
		}
		if r.Kind == "text" || r.Kind == "user_feedback" {
			owner = ""
		}
		prior := previousInput
		if r.Begin || r.Interrupted || r.Kind == "user_feedback" || r.Kind == "text" || r.Child || r.Invalid || r.Generated || r.Hidden || r.Service {
			previousInput = ""
		}
		if r.Text != "" && !r.Capabilities().Human {
			// Keep the candidate identity local. Only corroborated input is
			// indexed, eligible for matching or exposed as a user request.
			ob.NodeID = s.ScopedID("generic-candidate", r.Facts["human"], r.Text)
		}
		if r.Capabilities().Human {
			ob.Kind = "message"
			ob.Role = "user"
			ob.NodeID = s.ScopedID("generic-body", r.Text)
			if format == "json" {
				owner = oid
			}
			if activitysegment.GenericInput(r.Facts["human"], r.Parent, format == "jsonl", r.Capabilities().Timing) {
				requests = append(requests, GenericRequest{Previous: prior, ID: oid, Source: id, Session: sid, Turn: ob.TurnID, Agent: name, Repository: src.Repository(), Body: r.Text, Start: r.At, End: r.End, Cursor: c})
				previousInput = oid
			}
		}
		if u := r.Usage; u != nil && !r.Invalid && r.Total != nil && !r.Child {
			scope := oid
			allocate := format == "jsonl" && active.ID != "" && r.ID != ""
			if format == "json" && owner != "" {
				scope = owner
				allocate = true
			}
			kind := "message"
			// Unallocated events have no join to a task. A snapshot is a
			// cumulative image, never an extra response for the current turn.
			if !allocate || ms <= 0 || r.SessionTotal {
				kind = "owner"
				scope = oid
				if r.SessionTotal {
					kind = "session"
					scope = sid
				}
			}
			if kind == "message" || name != "kimi" && name != "kilocode" {
				ob.Kind = "usage"
				b.Usage = append(b.Usage, store.UsageEvent{
					ID: s.ScopedID("generic-usage", sid, key), SessionID: sid, TurnID: active.ID,
					ScopeID: scope, ScopeKind: kind, Ordinal: r.Position, TimestampMS: ms,
					Semantics: u.Semantics, InputTokens: u.Input, CachedTokens: u.CachedInput,
					CacheWriteTokens: u.CacheWrite, OutputTokens: u.Output, ReasoningTokens: u.Reasoning,
					NativeTotal: r.Total, Model: r.Model,
				})
			}
		}
		b.Observations = append(b.Observations, ob)
		if r.Finish {
			closeTurn("completed", ms)
		}
	}
	if active.ID != "" {
		b.Turns = append(b.Turns, active)
	}
	return b, requests, nil
}

// CollectGeneric accepts the complete authorization set of an isolated
// invocation. No implicit default providers. Discovery failure never counts
// as proof of deletion. Only a successful complete scan retires lost grants.
func CollectGeneric(ctx context.Context, s *store.Store, grants []ai.GenericGrant, review bool) (GenericStats, []GenericRequest, error) {
	stats := GenericStats{Proofs: map[string]GenericProof{}, Origins: map[string]int{}}
	var requests []GenericRequest
	var requestBytes int
	var sources []ai.GenericSource
	seen := map[string]bool{}
	if len(grants) == 0 || len(grants) > 32 {
		return stats, nil, store.ErrConflict
	}
	for _, g := range grants {
		list, e := ai.DiscoverGeneric(g)
		if e != nil {
			return stats, nil, e
		}
		if len(sources)+len(list) > 512 {
			return stats, nil, store.ErrConflict
		}
		sources = append(sources, list...)
	}
	found := map[string][]ai.LocalActivitySource{}
	for _, src := range sources {
		name, format, path := src.Location()
		id, e := s.SourceID(name, format, path)
		if e != nil || seen[id] || seen[path] {
			return stats, nil, store.ErrConflict
		}
		seen[id] = true
		seen[path] = true
		// A grant cannot import an already collected specialist file.
		for _, specialist := range []string{"codex", "claude", "opencode", "hermes"} {
			key, e := s.SourceID(specialist, format, path)
			if e != nil {
				return stats, nil, e
			}
			if _, exists, e := s.Cursor(ctx, key); e != nil || exists {
				return stats, nil, store.ErrConflict
			}
		}
		found[name] = append(found[name], ai.LocalActivitySource{Harness: name, Type: format, Path: path})
		old, exists, e := s.Cursor(ctx, id)
		if e != nil {
			return stats, nil, e
		}
		var prev ai.ClockoliJSONLCursor
		if exists && old.Status == "complete" {
			ok, e := s.VerifiedSourceVersion(ctx, id, old, proof(s, id, old, src))
			if e != nil {
				return stats, nil, e
			}
			if ok {
				prev = ai.ClockoliJSONLCursor{SourceID: old.SourceIdentity, Offset: old.Offset, SourceSize: old.SourceSize, PrefixSHA256: old.Fingerprint}
			}
		}
		read, e := src.Read(ctx, prev)
		if e != nil {
			return stats, nil, e
		}
		stats.Sources++
		stats.Decoded += read.Records
		stats.HashedBytes += read.HashedBytes
		var batch store.Batch
		var items []GenericRequest
		if read.Unchanged {
			stats.Unchanged++
		} else {
			batch, items, e = genericBatch(ctx, s, src, id, read, old, exists)
			if e == store.ErrConflict && read.Appended {
				read, e = src.Read(ctx, ai.ClockoliJSONLCursor{})
				if e == nil {
					stats.Decoded += read.Records
					batch, items, e = genericBatch(ctx, s, src, id, read, old, exists)
				}
			}
			if e != nil {
				return stats, nil, e
			}
			if read.Appended {
				stats.Appends++
			} else if exists {
				stats.Replacements++
			}
			if e = s.Apply(ctx, batch); e != nil {
				return stats, nil, fmt.Errorf("generic commit: %w", e)
			}
			old = batch.Source.CursorState
			if e = s.RecordVerifiedSourceVersion(ctx, id, old, proof(s, id, old, src)); e != nil {
				return stats, nil, e
			}
			stats.Observations += len(batch.Observations)
			stats.Usage += len(batch.Usage)
		}
		stats.Proofs[id] = GenericProof{path, old, src.Dependency()}
		if review && (name == "kimi" || name == "kilocode") && (read.Unchanged || read.Appended) {
			read, e = src.ReplayVerified(ctx, ai.ClockoliJSONLCursor{SourceID: old.SourceIdentity, Offset: old.Offset, SourceSize: old.SourceSize, PrefixSHA256: old.Fingerprint})
			if e != nil || read.Cursor.PrefixSHA256 != old.Fingerprint || read.Cursor.SourceID != old.SourceIdentity || read.Cursor.Offset != old.Offset {
				return stats, nil, store.ErrConflict
			}
			stats.Decoded += read.Records
			stats.HashedBytes += read.HashedBytes
			_, items, e = genericBatch(ctx, s, src, id, read, old, false)
			if e != nil {
				return stats, nil, e
			}
		}
		for _, r := range read.Events {
			stats.Origins[r.Facts["human"]]++
		}
		if !review || name != "kimi" && name != "kilocode" {
			continue
		}
		var index []store.IndexedActivity
		for _, r := range items {
			if e = s.VerifyGenericRequest(ctx, r.ID, id, r.Session, r.Turn, r.Body); e != nil {
				return stats, nil, e
			}
			requestBytes += len(r.Body)
			if len(requests) >= 20000 || requestBytes > 32<<20 {
				return stats, nil, store.ErrConflict
			}
			r.Cursor = old
			requests = append(requests, r)
			text := strings.ReplaceAll(r.Body, "\x00", " ")
			if len(text) > 2048 {
				text = text[:2048]
				for !utf8.ValidString(text) {
					text = text[:len(text)-1]
				}
			}
			index = append(index, store.IndexedActivity{ID: r.ID, Text: text})
		}
		started := time.Now()
		if e = s.ReplaceIndexedActivities(ctx, id, old, index); e != nil {
			return stats, nil, e
		}
		stats.IndexTime += time.Since(started)
		stats.Indexed += len(index)
	}
	for _, reg := range ai.GenericProviders() {
		name := reg.Name
		if _, e := ReconcileMissing(ctx, s, name, found[name]); e != nil {
			return stats, nil, e
		}
	}
	return stats, requests, nil
}
