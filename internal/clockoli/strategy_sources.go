package clockoli

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributioncorpus"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionsource"
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/pkg/ai"
)

type retrospective struct {
	cleanEvaluatedIDs         bool
	rawHermesPreperiod        bool
	store                     *activitystore.Store
	lo, contextLo, start, end time.Time
	collectionStart           time.Time
	committedProjection       bool
	sources                   []ai.LocalActivitySource
	events                    []d.Event
	scope, out, in            string
	tasks                     map[string]string
	generic                   *genericPass
}

func (r *retrospective) contextStart() time.Time {
	if r.contextLo.IsZero() {
		return r.lo
	}
	return r.contextLo
}

func (r *retrospective) add(ctx context.Context, e d.Event, steer bool) error {
	if e.At < r.contextStart().UnixMilli() || e.At >= r.end.UnixMilli() {
		return nil
	}
	if r.committedProjection && !r.collectionStart.IsZero() && e.At < r.collectionStart.UnixMilli() {
		// Earlier committed native text is context. It cannot become a ledger case.
		e.ContextOnly = true
		if e.Excluded {
			return nil
		}
	} else {
		ob, ok, err := r.store.ReconciliationObservationByID(ctx, e.Evidence)
		if err != nil {
			return err
		}
		if !ok || ob.Role != "user" || ob.TimestampMS != e.At {
			if r.committedProjection {
				return nil // Omit only the observation without verified ownership.
			}
			return fmt.Errorf("%s native observation mismatch at %d", e.Agent, e.Ordinal)
		}
	}
	if e.Excluded {
		r.events = append(r.events, e)
		return nil
	}
	raw := ""
	if e.Agent == "hermes" {
		raw = e.Text
	}
	if e.Agent == "hermes" && e.At < r.start.UnixMilli() {
		e.Text = d.Normalize(d.Clean(e.Text), e.Agent, "")
	} else {
		if !steer {
			projected, err := attributioncorpus.ProjectInstruction(e.Text)
			if err != nil {
				e.Text = "[local sanitization failed]"
				e.Unsafe = true
				r.events = append(r.events, e)
				return nil
			}
			e.Text = projected
		}
		if e.Text == "" || e.Agent == "codex" && d.Wrapper(e.Text) {
			return nil
		}
		if !utf8.ValidString(e.Text) {
			e.Text = "[local sanitization failed]"
			e.Unsafe = true
			r.events = append(r.events, e)
			return nil
		}
		e.Text = d.Normalize(e.Text, e.Agent, raw)
		if r.cleanEvaluatedIDs {
			e.Text = d.Clean(e.Text)
		}
	}
	r.events = append(r.events, e)
	return nil
}

func (r *retrospective) jsonl(ctx context.Context, src ai.LocalActivitySource, id string) error {
	f, err := os.Open(src.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	rd := bufio.NewReader(f)
	var offset int64
	var sid string
	var events []d.Event
	var metadata []map[string]any
	var texts []string
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return err
		}
		if len(line) == 0 {
			break
		}
		at := offset
		offset += int64(len(line))
		var rec struct {
			Type, SessionID, AgentID string
			Timestamp                time.Time
			IsSidechain, IsMeta      bool
			Payload                  json.RawMessage
			Message                  struct{ Content any }
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		text := ""
		if src.Harness == "codex" {
			switch rec.Type {
			case "session_meta":
				var m map[string]any
				if json.Unmarshal(rec.Payload, &m) != nil {
					return errors.New("invalid session metadata")
				}
				if x, _ := m["source"].(map[string]any); len(x) > 0 || m["parent_thread_id"] != nil && m["parent_thread_id"] != "" {
					return nil
				}
				metadata = append(metadata, m)
				key, _ := m["id"].(string)
				if sid != "" && sid != key {
					return errors.New("session identity changed")
				}
				sid = key
			case "response_item":
				var p struct {
					Type, Role string
					Content    []struct{ Type, Text string }
				}
				if json.Unmarshal(rec.Payload, &p) != nil || p.Type != "message" || p.Role != "user" {
					continue
				}
				var parts []string
				for _, item := range p.Content {
					if item.Type == "input_text" {
						parts = append(parts, item.Text)
					}
				}
				text = strings.Join(parts, " ")
			}
		} else if rec.Type == "user" && !rec.IsMeta && !rec.IsSidechain && rec.AgentID == "" {
			text = attributionsource.ClaudeText(rec.Message.Content)
		}
		if text == "" || rec.Timestamp.IsZero() || !rec.Timestamp.Before(r.end) {
			continue
		}
		texts = append(texts, text)
		events = append(events, d.Event{Agent: src.Harness, At: rec.Timestamp.UnixMilli(), Session: rec.SessionID, Ordinal: at, Text: text, Evidence: r.store.ScopedID("observation", id, fmt.Sprint(at), "message", "user")})
	}
	mask := attributionsource.InvocationMask(metadata, texts)
	for i, e := range events {
		if mask[i] {
			continue
		}
		if src.Harness == "codex" {
			e.Session = sid
		}
		e.Root = e.Session
		if err = r.add(ctx, e, false); err != nil {
			return err
		}
	}
	return nil
}

func historyFile(path string) (io.Reader, func(), error) {
	f, err := os.Open(filepath.Join(filepath.Dir(path), ".hermes_history"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, func() {}, nil
	}
	return f, func() { f.Close() }, err
}

func (r *retrospective) sqlite(ctx context.Context, src ai.LocalActivitySource, id string) error {
	if src.Harness == "opencode" {
		snap, err := attributionopencode.ReadRange(ctx, src.Path, r.contextStart(), r.end)
		if err != nil {
			return err
		}
		for _, u := range snap.Users {
			at, err := time.Parse(time.RFC3339Nano, u.Timestamp)
			if err != nil {
				return err
			}
			key := r.store.ScopedID("opencode-message", id, u.SessionID, u.MessageID)
			if err = r.add(ctx, d.Event{Agent: src.Harness, At: at.UnixMilli(), Session: u.SessionID, Root: u.SessionID, Ordinal: u.Ordinal, Text: u.Text, Evidence: r.store.ScopedID("observation", id, key)}, false); err != nil {
				return err
			}
		}
		return nil
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(src.Path), RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	h, closeHistory, err := historyFile(src.Path)
	if err != nil {
		return err
	}
	defer closeHistory()
	lower := r.contextStart().Unix()
	turns, err := d.Hermes(ctx, db, h, float64(lower), float64(r.start.Unix()), float64(r.end.Unix()))
	if err != nil {
		return err
	}
	for _, t := range turns {
		t.Evidence = r.store.ScopedID("observation", id, t.Session, "id:"+fmt.Sprint(t.Ordinal))
		if t.UID != "" {
			t.Evidence = r.store.ScopedID("observation", id, "uid:"+t.UID, "user", fmt.Sprint(t.At))
		}
		if r.rawHermesPreperiod && t.At < r.start.UnixMilli() {
			t.Text = d.Clean(t.Text)
			r.events = append(r.events, t.Event)
			continue
		}
		if err = r.add(ctx, t.Event, t.Steer); err != nil {
			return err
		}
	}
	return nil
}

func (r *retrospective) collect(ctx context.Context, src ai.LocalActivitySource) error {
	id, err := r.store.SourceID(src.Harness, src.Type, src.Path)
	if err != nil {
		return err
	}
	var previous int64
	for {
		var o activitycollect.Outcome
		switch src.Harness {
		case "hermes":
			o, err = activitycollect.CollectHermesDateRange(ctx, r.store, src, r.contextStart(), r.end)
		case "opencode":
			o, err = activitycollect.CollectOpenCodeDateRange(ctx, r.store, src, r.contextStart(), r.end)
		default:
			o, err = activitycollect.Collect(ctx, r.store, src)
		}
		if err == nil && o.Status == "complete" {
			break
		}
		if o.Status != "partial" || err != nil && !errors.Is(err, ai.ErrClockoliJSONLBudget) {
			return fmt.Errorf("incomplete %s collection %s (%v)", src.Harness, o.ErrorCode, err)
		}
		after, e := reconciliationCollectionOffset(ctx, r.store, id)
		if e != nil || after <= previous {
			return errors.New("incomplete cursor")
		}
		previous = after
	}
	r.sources = append(r.sources, src)
	if src.Type == "jsonl" {
		return r.jsonl(ctx, src, id)
	}
	return r.sqlite(ctx, src, id)
}

func (r *retrospective) discover(ctx context.Context, p AttributionRunPreparation) error {
	for _, agent := range []string{"codex", "claude", "hermes", "opencode"} {
		root := filepath.Join(r.in, agent)
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, de os.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return err
			}
			typ := "jsonl"
			switch agent {
			case "hermes", "opencode":
				if agent == "hermes" && de.Name() != "state.db" || agent == "opencode" && de.Name() != "opencode.db" {
					return nil
				}
				typ = "sqlite"
			default:
				if filepath.Ext(path) != ".jsonl" {
					return nil
				}
			}
			return r.collect(ctx, ai.LocalActivitySource{Harness: agent, Type: typ, Path: path})
		})
		if err != nil {
			return err
		}
	}
	g, err := genericConfig(r.in)
	if err != nil || g == nil {
		return err
	}
	if !g.authorized(p) {
		return errors.New("generic grant scope mismatch")
	}
	for _, a := range g.grant.Sources {
		if !strings.HasPrefix(filepath.Clean(a.Project), r.in+string(filepath.Separator)) || !strings.HasPrefix(filepath.Clean(a.Root), r.in+string(filepath.Separator)) {
			return errors.New("generic source outside snapshot")
		}
	}
	stats, requests, err := activitycollect.CollectGeneric(ctx, r.store, g.grant.Sources, true)
	if err != nil {
		return err
	}
	g.stats = stats
	r.generic = g
	unique := genericUniqueWitnesses(r.store, requests)
	for _, u := range requests {
		seg := attributionsource.GenericSegment{ID: u.ID, Source: u.Session, Agent: u.Agent, Repository: u.Repository, Text: u.Body, Turn: u.Turn, Start: u.Start, End: u.End}
		if !seg.Allowed() || !unique(u) || u.End.After(r.end) || !attributionparity.SafeLocalInput(u.Body) {
			continue
		}
		if r.store.VerifyGenericRequest(ctx, u.ID, u.Source, u.Session, u.Turn, u.Body) != nil {
			return activitystore.ErrConflict
		}
		if err = r.add(ctx, d.Event{Agent: u.Agent, Session: u.Session, Root: u.Session, Evidence: u.ID, At: u.Start.UnixMilli(), Text: u.Body}, false); err != nil {
			return err
		}
	}
	return nil
}
