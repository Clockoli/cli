package attributionsource

import (
	"context"
	"errors"
	"sort"
	"time"
)

// ExtractConfig selects a bounded native cohort already discovered and
// authenticated by the ordinary collector. The identity key stays local.
type ExtractConfig struct {
	Sources        map[string]Entry
	IdentityKey    []byte
	HermesState    string
	CohortStartUTC string
	CutoffUTC      string
	Generic        []GenericSegment
}

type ExtractedSource struct {
	NativeSessionID                                                                    string
	ID, Agent, Started, Ended, Title, Repository, Branch, Lineage, Parent, Fingerprint string
}

type ExtractedSegment struct {
	ID, SourceID, Agent, Locator, Timestamp, Origin, Request string
	NativeText                                               string `json:"-"` // Ephemeral original user content; never persisted by this API.
	UID                                                      string // Native Hermes message UID when present.
	Offset                                                   int64  // JSONL byte offset; -1 for SQLite sources.
	Inherited                                                bool
}

func (ExtractedSegment) MarshalJSON() ([]byte, error) { return nil, errors.New("local evidence") }

type Extraction struct {
	Result   Result
	Sources  []ExtractedSource
	Segments []ExtractedSegment
}

func (Extraction) MarshalJSON() ([]byte, error) { return nil, errors.New("local evidence") }

// Extract uses the frozen source projection and sanitization without creating
// a second SQLite database. It does not discover sources or infer ownership.
// Its output is ephemeral private text; the caller must never log it.
func Extract(ctx context.Context, c ExtractConfig) (Extraction, error) {
	var out Extraction
	cutoff, err := effectiveCutoff(c.CutoffUTC)
	if err != nil || len(c.IdentityKey) != 32 || len(c.Sources) > 2048 {
		return out, errors.New("invalid native extraction inputs")
	}
	var start time.Time
	if c.CohortStartUTC != "" {
		start, err = effectiveCutoff(c.CohortStartUTC)
		if err != nil || !start.Before(cutoff) {
			return out, errors.New("invalid native extraction window")
		}
	}
	if err = ctx.Err(); err != nil {
		return out, err
	}
	result := Result{Counts: map[string]int{}, Redactions: map[string]int{}}
	b := builder{key: c.IdentityKey, result: result, cutoff: cutoff, cohortStart: start}
	if err = b.generic(c.Generic); err != nil {
		return out, err
	}
	ids := make([]string, 0, len(c.Sources))
	lookup := map[string]string{}
	for sid, entry := range c.Sources {
		ids = append(ids, sid)
		if entry.Agent == "hermes" {
			if entry.NativeSessionID == "" || lookup[entry.NativeSessionID] != "" {
				return out, errors.New("invalid Hermes session inventory")
			}
			lookup[entry.NativeSessionID] = sid
		}
	}
	sort.Strings(ids)
	for _, sid := range ids {
		entry := c.Sources[sid]
		switch entry.Agent {
		case "codex", "claude":
			err = b.jsonl(ctx, sid, entry)
		case "opencode":
			err = b.opencode(ctx, sid, entry)
		case "hermes":
			continue
		default:
			return out, errors.New("unsupported native agent")
		}
		if err != nil {
			return out, err
		}
	}
	if len(lookup) > 0 {
		if c.HermesState == "" || start.IsZero() {
			return out, errors.New("bounded Hermes state required")
		}
		state, e := readOnly(c.HermesState, false)
		if e != nil {
			return out, e
		}
		err = b.hermesLive(ctx, state, lookup, start)
		closeErr := state.Close()
		if err != nil {
			return out, err
		}
		if closeErr != nil {
			return out, closeErr
		}
	}
	out = Extraction{Result: result, Sources: b.extractedSources, Segments: b.extractedSegments}
	return out, nil
}
